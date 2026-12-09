import { EngineError } from '../../infrastructure/docker/engine';
import { DockerResources } from '../../infrastructure/docker/resources';
import { selectedContainers } from './engine-runtime';
import { type ContainerInspect } from '../../infrastructure/docker/containers';
import type { SshService, SshTarget } from '../../infrastructure/ssh/ssh.service';
import { shellQuote as q } from '../pipelines/pipeline.validation';
import type { ServiceLogType } from './service-log-config';
import { systemdUnit, type MonitorSelector } from './monitor-selector';

export type MonitorStatus =
  | 'PENDING'
  | 'RUNNING'
  | 'STOPPED'
  | 'FAILED'
  | 'RESTARTING'
  | 'MISSING'
  | 'UNREACHABLE'
  | 'UNKNOWN';
export type MonitorEventKind =
  Exclude<MonitorStatus, 'PENDING' | 'RESTARTING'> | 'RESTARTED' | 'RECOVERED' | 'HOST_RECOVERED';
export interface RuntimeInstance {
  id: string;
  name: string;
  state: MonitorStatus;
  restarts: number | null;
  startedAt: string | null;
  runToken: string | null;
  exitCode: number | null;
}
export interface MonitorObservation {
  status: MonitorStatus;
  checkedAt: number | null;
  message: string;
  instances: RuntimeInstance[];
}
export const emptyObservation = (): MonitorObservation => ({
  status: 'PENDING',
  checkedAt: null,
  message: '等待首次采样',
  instances: [],
});
export function pendingObservationRow(locationId: string, dueAt: number) {
  const pending = emptyObservation();
  return {
    location_id: locationId,
    status: pending.status,
    checked_at: null,
    message: pending.message,
    instances_json: '[]',
    config_key: '',
    next_at: dueAt,
    lease: null,
    lease_until: 0,
  };
}
const words: Record<MonitorStatus, string> = {
  PENDING: '等待采样',
  RUNNING: '运行中',
  STOPPED: '已停止',
  FAILED: '运行故障',
  RESTARTING: '正在重启',
  MISSING: '未找到部署实例',
  UNREACHABLE: '无法连接服务器',
  UNKNOWN: '无法读取运行状态',
};
const severity: MonitorStatus[] = ['FAILED', 'RESTARTING', 'STOPPED', 'UNKNOWN', 'RUNNING'];
function number(value: string | undefined) {
  return value && /^\d{1,15}$/.test(value) ? Number(value) : null;
}
function result(
  status: MonitorStatus,
  message: string,
  instances: RuntimeInstance[] = [],
): MonitorObservation {
  return { status, message, instances, checkedAt: Date.now() };
}
function summarize(instances: RuntimeInstance[]) {
  const status = severity.find((s) => instances.some((i) => i.state === s)) ?? 'MISSING';
  const details = instances
    .filter((i) => i.state === status)
    .map(
      (i) => i.name + (i.state === 'FAILED' && i.exitCode ? '（退出码 ' + i.exitCode + '）' : ''),
    )
    .join('、');
  return result(status, details ? details + ' ' + words[status] : words[status], instances);
}

export function systemdObservation(unit: string, output: string, exitCode: number) {
  const props = Object.fromEntries(
    output
      .trim()
      .split(/\r?\n/)
      .map((line) => {
        const i = line.indexOf('=');
        return [line.slice(0, i), line.slice(i + 1)];
      }),
  );
  if (props.LoadState === 'not-found') return result('MISSING', '未找到 ' + unit);
  if (exitCode !== 0 || !props.LoadState || !props.ActiveState)
    return result('UNKNOWN', '无法读取 ' + unit + ' 的 systemd 状态');
  const state: MonitorStatus =
    props.ActiveState === 'failed' || props.LoadState === 'error'
      ? 'FAILED'
      : props.SubState?.startsWith('auto-restart')
        ? 'RESTARTING'
        : props.ActiveState === 'active' || props.ActiveState === 'reloading'
          ? 'RUNNING'
          : props.ActiveState === 'inactive' || props.ActiveState === 'deactivating'
            ? 'STOPPED'
            : 'UNKNOWN';
  return summarize([
    {
      id: unit,
      name: unit,
      state,
      restarts: number(props.NRestarts),
      startedAt: props.ExecMainStartTimestamp || null,
      runToken:
        props.InvocationID && !/^0+$/.test(props.InvocationID)
          ? props.InvocationID
          : props.ExecMainStartTimestampMonotonic || null,
      exitCode: number(props.ExecMainStatus),
    },
  ]);
}

export function dockerObservation(instances: { id: string; name: string }[], output: string) {
  const wanted = new Map(instances.map((i) => [i.id, i.name]));
  const states: RuntimeInstance[] = [];
  for (const line of output.split(/\r?\n/).filter(Boolean)) {
    const [id, status, health, count, started, code] = line.split('\t');
    const name = wanted.get(id);
    if (!name || number(count) === null || number(code) === null)
      return result('UNKNOWN', 'Docker 实例状态不完整');
    wanted.delete(id);
    const exitCode = number(code);
    const state: MonitorStatus =
      status === 'restarting'
        ? 'RESTARTING'
        : status === 'dead' || health === 'unhealthy' || (status === 'exited' && exitCode !== 0)
          ? 'FAILED'
          : status === 'running'
            ? 'RUNNING'
            : ['exited', 'paused', 'created', 'removing'].includes(status)
              ? 'STOPPED'
              : 'UNKNOWN';
    const startedAt = started && !started.startsWith('0001-') ? started : null;
    states.push({
      id,
      name,
      state,
      restarts: number(count),
      startedAt,
      runToken: startedAt,
      exitCode,
    });
  }
  return wanted.size ? result('UNKNOWN', '容器在采样期间发生变化') : summarize(states);
}

export async function sampleLocation(
  ssh: SshService,
  target: SshTarget,
  type: ServiceLogType,
  selector: MonitorSelector,
  runtimeName: string | null,
  signal: AbortSignal,
) {
  const command = async (script: string) => {
    const output = await ssh.execute(
      target,
      'bash -c ' + q('set -eu\nexport LC_ALL=C\n' + script),
      { signal, timeout: 12, captureStdout: true },
    );
    if (Buffer.byteLength(output.stdout ?? '') > 128 * 1024) return { code: 1, text: '' };
    return { code: output.exitCode, text: output.stdout ?? '' };
  };
  if (type === 'SYSTEMD') {
    const unit = systemdUnit(selector, runtimeName);
    const props =
      'LoadState,ActiveState,SubState,NRestarts,InvocationID,ExecMainStartTimestamp,ExecMainStartTimestampMonotonic,ExecMainStatus';
    const output = await command('systemctl show --property=' + props + ' -- ' + q(unit));
    return systemdObservation(unit, output.text, output.code);
  }
  return ssh
    .withDocker(target, { timeout: 12, signal, singleConnection: true }, async (engine) => {
      const instances = await selectedContainers(engine, selector, runtimeName);
      if (!instances.length) return result('MISSING', words.MISSING);
      const states = await Promise.all(
        instances.map(async (item) => {
          const c = await new DockerResources(engine).container<ContainerInspect>(item.id);
          return [
            c.Id,
            c.State.Status,
            c.State.Health?.Status ?? '',
            c.RestartCount,
            c.State.StartedAt,
            c.State.ExitCode,
          ].join('\t');
        }),
      );
      return dockerObservation(instances, states.join('\n'));
    })
    .catch((error) => {
      if (error instanceof EngineError && error.status === 404)
        return result('UNKNOWN', '容器在采样期间发生变化');
      throw error;
    });
}

export function observationChanges(previous: MonitorObservation, current: MonitorObservation) {
  const changes: { kind: MonitorEventKind; message: string; instances?: RuntimeInstance[] }[] = [];
  const kind = (s: MonitorStatus): MonitorEventKind =>
    s === 'RESTARTING' ? 'RESTARTED' : s === 'PENDING' ? 'UNKNOWN' : s;
  if (previous.status !== current.status) {
    const recovered = current.status === 'RUNNING' && previous.status !== 'PENDING';
    changes.push({
      kind: recovered ? 'RECOVERED' : kind(current.status),
      instances:
        current.status === 'UNKNOWN' ||
        current.status === 'UNREACHABLE' ||
        !current.instances.length
          ? previous.instances
          : current.instances.filter((i) => i.state === current.status),
      message: recovered ? '运行恢复，' + current.message : current.message,
    });
  }
  const previousInstances = new Map(previous.instances.map((i) => [i.name, i]));
  for (const instance of current.instances) {
    const prior = previousInstances.get(instance.name);
    if (!prior) {
      if (previous.status === current.status && instance.state !== 'RUNNING')
        changes.push({
          kind: kind(instance.state),
          instances: [instance],
          message: instance.name + ' ' + words[instance.state],
        });
      continue;
    }
    const counterIncreased =
      instance.restarts !== null && prior.restarts !== null && instance.restarts > prior.restarts;
    const restarted =
      counterIncreased ||
      (instance.state === 'RUNNING' &&
        prior.state === 'RUNNING' &&
        (prior.id !== instance.id ||
          (prior.runToken && instance.runToken && prior.runToken !== instance.runToken)));
    if (
      restarted &&
      !(
        current.status === 'RESTARTING' &&
        previous.status !== current.status &&
        instance.state === 'RESTARTING'
      )
    ) {
      const message =
        instance.name +
        ' 发生重启' +
        (counterIncreased ? '，自动重启计数 ' + prior.restarts + ' → ' + instance.restarts : '');
      const recovery = changes.find((c) => c.kind === 'RECOVERED');
      if (recovery) recovery.message += '。' + message;
      else changes.push({ kind: 'RESTARTED', message, instances: [instance] });
    }
    if (
      previous.status === current.status &&
      prior.state !== instance.state &&
      prior.state !== 'RESTARTING' &&
      instance.state !== 'RESTARTING'
    )
      changes.push({
        kind: instance.state === 'RUNNING' ? 'RECOVERED' : kind(instance.state),
        instances: [instance],
        message: instance.name + ' ' + words[instance.state],
      });
  }
  if (
    current.instances.length &&
    current.status !== 'UNREACHABLE' &&
    current.status !== 'UNKNOWN'
  ) {
    const observed = new Set(current.instances.map((i) => i.name));
    for (const prior of previous.instances) {
      if (!observed.has(prior.name))
        changes.push({
          kind: 'MISSING',
          message: prior.name + ' 已从部署位置移除',
          instances: [prior],
        });
    }
  }
  return changes;
}
