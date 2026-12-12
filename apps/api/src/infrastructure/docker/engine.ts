import type { BuildEndpoint } from './go-image-build';
import { DockerAccessError } from './diagnostics';
import { Agent, request, type IncomingMessage, type RequestOptions } from 'node:http';
import { Readable } from 'node:stream';
import { pipeline } from 'node:stream/promises';

export class EngineError extends Error {
  constructor(
    readonly status: number,
    readonly diagnostic?: DockerAccessError,
  ) {
    super(diagnostic?.message ?? 'Docker Engine 请求失败（HTTP ' + status + '）');
  }
}

export async function readBytes(stream: Readable, limit = 5 * 1024 * 1024) {
  const chunks: Buffer[] = [];
  let bytes = 0;
  for await (const chunk of stream) {
    const buf = Buffer.from(chunk);
    bytes += buf.length;
    if (bytes > limit) throw Error('Docker Engine 响应超过大小限制');
    chunks.push(buf);
  }
  return Buffer.concat(chunks, bytes);
}

export class DockerEngine {
  private prefix = '';
  constructor(
    private readonly options: Pick<RequestOptions, 'agent' | 'socketPath'>,
    readonly signal: AbortSignal,
    readonly buildEndpoint?: () => BuildEndpoint,
  ) {}

  get apiMinorVersion() {
    return Number(this.prefix.slice('/v1.'.length));
  }

  async negotiate() {
    const pong = await readBytes(await this.stream('/_ping'), 32);
    if (pong.toString('ascii').trim() !== 'OK') throw new DockerAccessError('ENGINE_PROTOCOL');
    const info = await this.json<{ ApiVersion: string; MinAPIVersion?: string }>('/version');
    const minor = (v: string) => (/^1\.\d+$/.test(v) ? Number(v.slice(2)) : NaN);
    const selected = Math.min(47, minor(info.ApiVersion));
    const minimum = minor(info.MinAPIVersion ?? '1.0');
    if (
      !Number.isInteger(selected) ||
      !Number.isInteger(minimum) ||
      selected < Math.max(41, minimum)
    )
      throw new DockerAccessError('ENGINE_VERSION');
    this.prefix = '/v1.' + selected;
  }

  async stream(
    path: string,
    method = 'GET',
    body?: Readable,
    headers?: Record<string, string>,
  ): Promise<IncomingMessage> {
    this.signal.throwIfAborted();
    const res = await new Promise<IncomingMessage>((resolve, reject) => {
      const req = request(
        { ...this.options, method, path: this.prefix + path, signal: this.signal, headers },
        resolve,
      );
      req.on('error', reject);
      if (body) void pipeline(body, req).catch(reject);
      else req.end();
    });
    if (!res.statusCode || res.statusCode < 200 || res.statusCode >= 300) {
      // A refused optional read must not discard the verified channel used by other sections.
      // Error envelopes can contain host paths, Registry credentials or arbitrary driver data.
      const info = await readBytes(res, 8192).catch(() => {
        res.destroy();
        return Buffer.alloc(0);
      });
      if (res.statusCode === 401 || res.statusCode === 403)
        throw new EngineError(res.statusCode, new DockerAccessError('ENGINE_PERMISSION'));
      if (
        path.includes('/logs?') &&
        [400, 500, 501].includes(res.statusCode ?? 0) &&
        /logging driver does not support.*read/i.test(info.toString())
      )
        throw new EngineError(res.statusCode!, new DockerAccessError('LOG_DRIVER'));
      throw new EngineError(res.statusCode ?? 0);
    }
    return res;
  }

  async json<T>(path: string): Promise<T> {
    const read = async () =>
      JSON.parse((await readBytes(await this.stream(path))).toString('utf8')) as T;
    try {
      return await read();
    } catch (error) {
      const code = (error as NodeJS.ErrnoException)?.code;
      if (
        this.signal.aborted ||
        !['ECONNRESET', 'EPIPE', 'ERR_STREAM_PREMATURE_CLOSE'].includes(code ?? '')
      )
        throw error;
      // No bytes have been exposed to the caller. Never replay mutations or streaming consumers.
      return read();
    }
  }
}

export function managerEngineSocket(isolatedSocket?: string) {
  if (isolatedSocket) return isolatedSocket;
  const address = (process.env.DOCKER_HOST ?? 'unix:///var/run/docker.sock').replace(
    /^unix:\/\//,
    '',
  );
  if (
    !address.startsWith('/') ||
    address.includes('..') ||
    (process.env.DOCKER_CONTEXT && process.env.DOCKER_CONTEXT !== 'default')
  )
    throw Error('请配置明确的本机 Docker Unix Socket');
  return address;
}

export async function withLocalEngine<T>(
  socketPath: string,
  signal: AbortSignal,
  run: (engine: DockerEngine) => Promise<T>,
) {
  const agent = new Agent({ keepAlive: true, maxSockets: 4 });
  try {
    const engine = new DockerEngine({ socketPath, agent }, signal, () => ({ socket: socketPath }));
    try {
      await engine.negotiate();
    } catch (error) {
      const code = (error as NodeJS.ErrnoException)?.code;
      if (code === 'EACCES' || code === 'EPERM') throw new DockerAccessError('SOCKET_PERMISSION');
      if (code === 'ENOENT' || code === 'ECONNREFUSED')
        throw new DockerAccessError('SOCKET_UNAVAILABLE');
      throw error;
    }
    return await run(engine);
  } finally {
    agent.destroy();
  }
}
