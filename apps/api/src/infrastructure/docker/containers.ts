import { DockerAccessError } from './diagnostics';
import { DockerEngine } from './engine';
import { StringDecoder } from 'node:string_decoder';
import type { Readable } from 'node:stream';

export interface Container {
  Id: string;
  Names: string[];
  Image: string;
  State: string;
  Status: string;
  Labels?: Record<string, string>;
  Mounts?: Array<{
    Type: string;
    Name?: string;
    Source?: string;
    Destination: string;
    RW: boolean;
  }>;
  Ports?: Array<{ IP?: string; PublicPort?: number; PrivatePort: number; Type: string }>;
}
export interface ContainerInspect {
  Id: string;
  Name: string;
  RestartCount: number;
  HostConfig?: { LogConfig?: { Type?: string } };
  Image: string;
  Config: { Image: string; Tty: boolean; Labels?: Record<string, string> };
  State: { Status: string; Health?: { Status: string }; StartedAt: string; ExitCode: number };
}

export function labels(value?: Record<string, string>) {
  return {
    runtimeLabel: value?.['io.veyops.service'] ?? '',
    composeProject: value?.['com.docker.compose.project'] ?? '',
    composeService: value?.['com.docker.compose.service'] ?? '',
  };
}
export function containerPath(id: string) {
  if (!/^[a-f0-9]{64}$/.test(id)) throw Error('无效的容器 ID');
  return '/containers/' + id;
}
export function listContainers(engine: DockerEngine) {
  return engine.json<Container[]>('/containers/json?all=1');
}

export async function* containerFrames(stream: Readable, tty: boolean) {
  let pending: Buffer = Buffer.alloc(0);
  let remaining = 0;
  let source: 'stdout' | 'stderr' = 'stdout';
  for await (const chunk of stream) {
    let bytes = Buffer.from(chunk);
    if (tty) {
      yield { bytes, source: 'stdout' as const };
      continue;
    }
    if (pending.length) {
      bytes = Buffer.concat([pending, bytes]);
      pending = Buffer.alloc(0);
    }
    while (bytes.length) {
      if (!remaining) {
        if (bytes.length < 8) {
          pending = bytes;
          break;
        }
        if (![1, 2].includes(bytes[0]!) || bytes.readUIntBE(1, 3) !== 0)
          throw Error('无效 Docker 日志帧');
        source = bytes[0] === 2 ? 'stderr' : 'stdout';
        remaining = bytes.readUInt32BE(4);
        bytes = bytes.subarray(8);
        if (!remaining) continue;
      }
      const n = Math.min(remaining, bytes.length);
      if (n) yield { source, bytes: bytes.subarray(0, n) };
      remaining -= n;
      bytes = bytes.subarray(n);
    }
  }
  if (pending.length || remaining) throw Error('Docker 日志帧中断');
}

export async function dockerLogEntries(
  engine: DockerEngine,
  id: string,
  tty: boolean,
  options: { tail?: number; since?: string; skip?: number; limit: number; driver?: string },
) {
  if (options.driver === 'none') throw new DockerAccessError('LOG_DRIVER');
  const query = new URLSearchParams({ stdout: '1', stderr: '1', timestamps: '1' });
  if (options.tail) query.set('tail', String(options.tail));
  if (options.since) {
    // Engine accepts Unix seconds with a nanosecond fraction.
    const ms = Date.parse(options.since);
    const fraction = options.since.match(/\.(\d+)/)?.[1] ?? '0';
    query.set('since', Math.floor(ms / 1000) + '.' + fraction);
  }
  const response = await engine.stream(containerPath(id) + '/logs?' + query);
  type LogLine = { text: string; source: 'stdout' | 'stderr' | 'combined' };
  type Pending = LogLine & { complete: boolean };
  const output: LogLine[] = [];
  const pending: Pending[] = [];
  const channels = new Map<LogLine['source'], { decoder: StringDecoder; line?: Pending }>();
  const budget = 2 * 1024 * 1024;
  let skip = options.skip ?? 0,
    buffered = 0,
    outputBytes = 0;
  function flush() {
    while (pending[0]?.complete && output.length < options.limit) {
      const { text, source } = pending.shift()!;
      const bytes = Buffer.byteLength(text) + 1;
      buffered -= bytes;
      if (skip && text.startsWith(options.since + ' ')) {
        skip--;
        continue;
      }
      outputBytes += bytes;
      if (outputBytes > budget) throw Error('单次日志输出超过 2 MiB');
      output.push({ text, source });
    }
  }
  function append(source: LogLine['source'], text: string) {
    const channel = channels.get(source)!;
    const parts = text.split('\n');
    for (const [i, part] of parts.entries()) {
      const complete = i < parts.length - 1;
      if (!part && !complete) continue;
      if (!channel.line) {
        channel.line = { source, text: '', complete: false };
        if (pending.length >= 2048) throw Error('交错日志超过读取限制');
        pending.push(channel.line);
        buffered++;
      }
      buffered += Buffer.byteLength(part);
      if (buffered > budget) throw Error('日志行或未完成日志超过 2 MiB');
      channel.line.text += part;
      if (complete) {
        channel.line.complete = true;
        channel.line = undefined;
        flush();
        if (output.length >= options.limit) return;
      }
    }
  }
  try {
    for await (const frame of containerFrames(response, tty)) {
      const source = tty ? 'combined' : frame.source;
      if (!channels.has(source)) channels.set(source, { decoder: new StringDecoder('utf8') });
      append(source, channels.get(source)!.decoder.write(frame.bytes));
      if (output.length >= options.limit) return output;
    }
    for (const [source, channel] of channels) {
      append(source, channel.decoder.end());
      if (channel.line) channel.line.complete = true;
    }
    flush();
    return output;
  } finally {
    response.destroy();
  }
}

export async function dockerLogs(...args: Parameters<typeof dockerLogEntries>) {
  return (await dockerLogEntries(...args)).map((line) => line.text);
}
