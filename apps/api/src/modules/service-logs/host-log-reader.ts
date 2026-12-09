import { DockerResources } from '../../infrastructure/docker/resources';
import { selectedContainers } from './engine-runtime';
import { dockerDiagnostic } from '../../infrastructure/docker/diagnostics';
import { dockerLogEntries, type ContainerInspect } from '../../infrastructure/docker/containers';
import { systemdUnit, type MonitorSelector } from './monitor-selector';
import { createHash } from 'node:crypto';
import type { Selectable } from 'kysely';
import type { ServiceLogSchema } from '../../core/database/service-log-schema';
import type { SshService, SshTarget } from '../../infrastructure/ssh/ssh.service';
import { shellQuote as q } from '../pipelines/pipeline.validation';
import { redactTaskLog } from '../tasks/task-log.service';
import { redactText } from '../../infrastructure/ssh/secret-redactor';

type Source = Selectable<ServiceLogSchema['service_log_sources']>;
export interface LogInstance {
  id: string;
  name: string;
}
interface DockerCursor {
  stamp: string;
  count: number;
}
interface JournalCursor {
  journal: string;
  at: number;
}
type Cursor = DockerCursor | JournalCursor;
export const batchSize = 150;
export const retentionDays = 7;
export const maxEntriesPerSource = 5000;
const safeJournalCursor = (s: unknown): s is string =>
  typeof s === 'string' && s.length > 0 && s.length < 1024 && !/[\s\x00-\x1f]/.test(s);
const dockerTimestamp = /^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d{1,9})?(?:Z|[+-]\d{2}:\d{2})$/;
export class LogSourceUnavailable extends Error {}
class JournalCursorExpired extends LogSourceUnavailable {}

export function journalUnavailable(diagnostic: string) {
  return /permission denied|not seeing messages|no journal files were (?:opened|found)/i.test(
    diagnostic,
  );
}

export function redactLogMessage(message: string, secrets: string[]) {
  const known = redactText(message, secrets)
    .replace(
      /("(?:authorization|password|api[_-]?key|access[_-]?token|refresh[_-]?token|secret|cookie|set-cookie)"\s*:\s*)"(?:\\.|[^"\\])*"/gi,
      '$1"[REDACTED]"',
    )
    .replace(/(\bauthorization\s*[:=]\s*(?:Bearer|Basic)\s+)\S+/gi, '$1[REDACTED]')
    .replace(/(\b(?:set-cookie|cookie):[ \t]*).*$/gim, '$1[REDACTED]')
    .replace(
      /((?:https?|postgres(?:ql)?|mysql|rediss?):\/\/[^\s/@:]+:)[^\s/@]+@/gi,
      '$1[REDACTED]@',
    );
  return redactTaskLog(known).replace(/\x00/g, '�');
}

export class HostLogReader {
  constructor(
    private readonly ssh: SshService,
    private readonly target: SshTarget,
    private readonly runtimeName: string | null,
    private readonly secrets: string[],
    private readonly signal: AbortSignal,
    private readonly selector: MonitorSelector = { kind: 'RUNTIME_NAME' },
  ) {}
  private async command(script: string, failure: string) {
    // IDs, journal cursors and timestamps are protocol fields; redact only decoded messages.
    let diagnostic = '';
    const result = await this.ssh.execute(
      this.target,
      'bash -c ' + q('set -eu\nexport LC_ALL=C\n' + script),
      {
        signal: this.signal,
        timeout: 15,
        captureStdout: true,
        onData: (chunk, stream) => {
          if (stream === 'stderr') diagnostic = (diagnostic + chunk).slice(-2000);
        },
      },
    );
    if (/failed to seek.*cursor|cursor.*not found/i.test(diagnostic))
      throw new JournalCursorExpired('journal 游标已失效');
    if (journalUnavailable(diagnostic))
      throw new LogSourceUnavailable('无法访问系统日志，请核对 journal 存储和读取权限');
    if (result.exitCode !== 0 || result.stdout === undefined)
      throw new LogSourceUnavailable(failure);
    if (Buffer.byteLength(result.stdout) > 2 * 1024 * 1024)
      throw new LogSourceUnavailable('单次日志输出超过 2 MiB');
    return result.stdout;
  }
  async instances(type: Source['type']): Promise<LogInstance[]> {
    if (type === 'SYSTEMD') {
      const unit = systemdUnit(this.selector, this.runtimeName);
      const result = await this.command(
        'systemctl show --property=LoadState --value -- ' + q(unit),
        '无法读取 systemd 单元状态',
      );
      if (result.trim() !== 'loaded') throw new LogSourceUnavailable('未找到约定的 systemd 单元');
      return [{ id: unit, name: unit }];
    }
    const matches = await this.ssh.withDocker(
      this.target,
      { timeout: 15, signal: this.signal },
      (e) => selectedContainers(e, this.selector, this.runtimeName),
    );
    if (!matches.length) throw new LogSourceUnavailable('未找到匹配的 Docker 容器');
    return matches;
  }
  async read(source: Source, instance: LogInstance, stored?: string) {
    const prior: Cursor | undefined = stored ? JSON.parse(stored) : undefined;
    const isDocker = source.type === 'DOCKER';
    const startMs = Math.max(Number(source.read_from), Date.now() - retentionDays * 86400000);
    const readDocker =
      prior &&
      'stamp' in prior &&
      Number.isSafeInteger(prior.count) &&
      prior.count >= 0 &&
      Date.parse(prior.stamp) >= startMs
        ? prior
        : undefined;
    const readJournal = prior && 'journal' in prior && prior.at >= startMs ? prior : undefined;
    const limit = batchSize + 1;
    let command = '',
      fallback: string | undefined;
    if (!isDocker) {
      const args =
        'journalctl --system --no-pager --output=json --output-fields=MESSAGE --unit=' +
        q(instance.id);
      const from = ' --since=' + q('@' + Math.floor((readJournal?.at ?? startMs) / 1000));
      const position =
        readJournal && safeJournalCursor(readJournal.journal)
          ? ' --after-cursor=' + q(readJournal.journal)
          : from;
      command = args + position + ' | head -n ' + limit;
      if (position !== from) fallback = args + from + ' | head -n ' + limit;
    }
    // Reaching this page's limit closes the pipe; other Docker/journalctl errors must survive.
    const limited = (pipe: string) =>
      this.command(
        pipe +
          '\nrc=("${PIPESTATUS[@]}")\n[[ "${rc[1]}" == 0 && ( "${rc[0]}" == 0 || "${rc[0]}" == 141 ) ]]',
        '无法读取 journal 或已有游标已失效，请核对单元与读取权限',
      );
    let lines: { text: string; source: 'journal' | 'combined' | 'stdout' | 'stderr' }[];
    let notice: string | undefined;
    if (isDocker) {
      try {
        lines = await this.ssh.withDocker(
          this.target,
          { timeout: 15, signal: this.signal, singleConnection: true },
          async (engine) => {
            const obj = await new DockerResources(engine).container<ContainerInspect>(instance.id);
            return dockerLogEntries(engine, instance.id, obj.Config.Tty, {
              since: readDocker?.stamp ?? new Date(startMs).toISOString(),
              skip: readDocker?.count,
              limit,
              driver: obj.HostConfig?.LogConfig?.Type,
            });
          },
        );
      } catch (error) {
        if (this.signal.aborted) throw error;
        throw new LogSourceUnavailable(
          dockerDiagnostic(error, '无法读取 Docker 日志，请核对容器、日志格式和权限'),
        );
      }
    } else {
      let result: string;
      try {
        result = await limited(command);
      } catch (error) {
        if (!fallback || !(error instanceof JournalCursorExpired)) throw error;
        result = await limited(fallback);
        notice = 'journal 已轮转，已从上次读取时间继续采集';
      }
      const rows = result.split('\n');
      if (rows.at(-1) === '') rows.pop();
      lines = rows.map((text) => ({ text, source: 'journal' }));
    }
    const entries: ServiceLogSchema['service_log_entries'][] = [];
    let cursor: Cursor | undefined =
      readDocker ?? (notice && readJournal ? { journal: '', at: readJournal.at } : readJournal);
    for (const { text: line, source: stream } of lines.slice(0, batchSize)) {
      let msg: string,
        identity: string,
        at: number,
        subMillisecond: number,
        ordinal = 0;
      if (isDocker) {
        const split = line.indexOf(' ');
        const stamp = line.slice(0, split);
        if (split < 0 || !dockerTimestamp.test(stamp) || !Number.isFinite(Date.parse(stamp)))
          throw new LogSourceUnavailable('Docker 日志缺少可验证的时间戳');
        const count: number =
          cursor && 'stamp' in cursor && cursor.stamp === stamp ? cursor.count + 1 : 1;
        cursor = { stamp, count };
        at = Date.parse(stamp);
        subMillisecond = Number((stamp.match(/\.(\d+)/)?.[1] ?? '').padEnd(9, '0').slice(3, 9));
        ordinal = count;
        identity = stamp + '#' + count;
        msg = line.slice(split + 1);
      } else {
        const item = JSON.parse(line);
        if (!safeJournalCursor(item.__CURSOR) || !/^\d{1,18}$/.test(item.__REALTIME_TIMESTAMP))
          throw new LogSourceUnavailable('journal 缺少可验证的日志游标');
        at = Math.floor(Number(item.__REALTIME_TIMESTAMP) / 1000);
        subMillisecond = Number(BigInt(item.__REALTIME_TIMESTAMP) % 1000n) * 1000;
        identity = item.__CURSOR;
        cursor = { journal: identity, at };
        msg = typeof item.MESSAGE === 'string' ? item.MESSAGE : '[二进制或超长 journal 内容]';
      }
      if (at < startMs) continue;
      const hash = createHash('sha256')
        .update(JSON.stringify([source.id, instance.id, identity]))
        .digest('hex');
      // Sort entries that share a DB millisecond by the original subsecond timestamp and position.
      const id =
        subMillisecond.toString(16).padStart(5, '0') +
        ordinal.toString(16).padStart(8, '0') +
        hash.slice(0, 51);
      const clean = redactLogMessage(msg, this.secrets);
      entries.push({
        id,
        source_id: source.id,
        instance_id: instance.id,
        instance_name: instance.name,
        at,
        stream,
        message: clean.length > 8192 ? clean.slice(0, 8192) + '…' : clean,
      });
    }
    return {
      entries,
      cursor: cursor && JSON.stringify(cursor),
      more: lines.length > batchSize,
      notice,
    };
  }
}
