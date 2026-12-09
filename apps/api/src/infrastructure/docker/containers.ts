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

export async function dockerLogs(
  engine: DockerEngine,
  id: string,
  tty: boolean,
  options: { tail?: number; since?: string; skip?: number; limit: number },
) {
  const query = new URLSearchParams({ stdout: '1', stderr: '1', timestamps: '1' });
  if (options.tail) query.set('tail', String(options.tail));
  if (options.since) {
    // Engine accepts Unix seconds with a nanosecond fraction.
    const ms = Date.parse(options.since);
    const fraction = options.since.match(/\.(\d+)/)?.[1] ?? '0';
    query.set('since', Math.floor(ms / 1000) + '.' + fraction);
  }
  const response = await engine.stream(containerPath(id) + '/logs?' + query);
  const decoder = new StringDecoder('utf8');
  let pending = '',
    size = 0,
    skip = options.skip ?? 0;
  const lines: string[] = [];
  const accept = (line: string) => {
    if (skip && line.startsWith(options.since + ' ')) {
      skip--;
      return;
    }
    size += Buffer.byteLength(line) + 1;
    if (size > 2 * 1024 * 1024) throw Error('单次日志输出超过 2 MiB');
    lines.push(line);
  };
  try {
    for await (const { bytes } of containerFrames(response, tty)) {
      const parts = (pending + decoder.write(bytes)).split('\n');
      pending = parts.pop()!;
      for (const line of parts) {
        accept(line);
        if (lines.length >= options.limit) return lines;
      }
      if (Buffer.byteLength(pending) > 2 * 1024 * 1024) throw Error('日志行超过限制');
    }
    pending += decoder.end();
    if (pending) accept(pending);
    return lines;
  } finally {
    response.destroy();
  }
}
