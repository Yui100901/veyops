import { DockerAccessError, forwardError } from '../docker/diagnostics';
import { DockerSessionLimits } from '../docker/session-limits';
import type { Readable, Writable } from 'node:stream';
import { Injectable } from '@nestjs/common';
import { Agent } from 'node:http';
import type { Socket } from 'node:net';
import { DockerEngine } from '../docker/engine';
import { Client, ClientChannel, ConnectConfig } from 'ssh2';
import { createHash, timingSafeEqual } from 'node:crypto';
import { StringDecoder } from 'node:string_decoder';
import { CredentialsService } from '../../modules/credentials/credentials.service';
import { redactText, SecretRedactor } from './secret-redactor';
import { serverProbeCommand } from './server-probe';
import type { SFTPWrapper } from 'ssh2';
import { shellQuote } from '../../modules/pipelines/pipeline.validation';
import { resolveExecutionVariables, type ExecutionVariables } from '../execution-variables';

export interface SshTarget {
  id: string;
  name: string;
  host: string;
  port: number;
  username: string;
  credentialId: string | null;
  hostKeyFingerprint: string | null;
  dockerSocketPath?: string;
  credentialNonce?: string;
}
export interface SshOptions {
  timeout: number;
  signal?: AbortSignal;
  onData?: (text: string, stream: 'stdout' | 'stderr') => void;
  /** Internal protocol data only. The stream passed to onData is always redacted. */
  captureStdout?: boolean;
  /** Private non-interactive protocol input, never included in the command or task output. */
  stdin?: string | Buffer;
  /** Internal line handshake for a platform-owned duplex command, without a terminal. */
  handshake?:{line:string;onReady:()=>void};
  interactiveInput?: (write: (line: string) => Promise<void>, signal: AbortSignal) => Promise<void>;
  secrets?: string[];
  variables?: ExecutionVariables;
}
type DockerOptions = SshOptions & { singleConnection?: boolean };
export type SshFailurePhase = 'CONNECTION' | 'AUTHENTICATION' | 'DISPATCHED';
export class SshExecutionError extends Error {
  constructor(
    message: string,
    public readonly kind: 'FAILED' | 'TIMED_OUT' | 'CANCELLED' | 'NEEDS_ATTENTION' = 'FAILED',
    public readonly phase?: SshFailurePhase,
  ) {
    super(message);
  }
}

export class SshHostKeyMismatchError extends SshExecutionError {
  readonly diagnostic = new DockerAccessError('HOST_KEY');
  constructor(kind: 'FAILED' | 'NEEDS_ATTENTION' = 'FAILED') {
    super(
      'SSH 主机指纹与已确认值不一致，连接已中止',
      kind,
      kind === 'FAILED' ? 'CONNECTION' : undefined,
    );
  }
}

export interface SshHostKey {
  algorithm: string;
  fingerprint: string;
}

export function fingerprintMatches(rawKey: Buffer, expected: string): boolean {
  const digest = createHash('sha256').update(rawKey).digest();
  const normalized = expected.trim();
  const actual = normalized.startsWith('SHA256:')
    ? digest.toString('base64').replace(/=+$/, '')
    : digest.toString('hex');
  const wanted = normalized.startsWith('SHA256:')
    ? normalized.slice(7).replace(/=+$/, '')
    : normalized.toLowerCase();
  return (
    actual.length === wanted.length && timingSafeEqual(Buffer.from(actual), Buffer.from(wanted))
  );
}

@Injectable()
export class SshService {
  private readonly dockerSessions = new DockerSessionLimits();
  private readonly dockerShutdown = new AbortController();
  onApplicationShutdown() {
    this.dockerShutdown.abort();
  }
  constructor(private readonly credentials: CredentialsService) {}

  async withReleaseTarget<T>(
    target: SshTarget,
    options: SshOptions,
    run: (
      binding: { target: SshTarget; credential: Record<string, string> },
      signal: AbortSignal,
    ) => Promise<T>,
  ): Promise<T> {
    if (!target.credentialId || !target.credentialNonce || !target.hostKeyFingerprint)
      throw new SshExecutionError('发布需要已确认的 SSH 凭据修订和主机指纹');
    const signal = AbortSignal.any([
      this.dockerShutdown.signal,
      AbortSignal.timeout(options.timeout * 1000),
      ...(options.signal ? [options.signal] : []),
    ]);
    return this.dockerSessions.run(target.id, signal, async () => {
      const credential = await this.credentials.decrypt(
        target.credentialId!,
        target.credentialNonce,
      );
      return run(
        {
          target: {
            ...target,
            dockerSocketPath: target.dockerSocketPath ?? '/var/run/docker.sock',
          },
          credential,
        },
        signal,
      );
    });
  }

  async withDocker<T>(
    target: SshTarget,
    options: DockerOptions,
    run: (engine: DockerEngine) => Promise<T>,
  ): Promise<T> {
    const deadline = AbortSignal.timeout(options.timeout * 1000);
    const signal = AbortSignal.any([
      this.dockerShutdown.signal,
      deadline,
      ...(options.signal ? [options.signal] : []),
    ]);
    return this.dockerSessions.run(target.id, signal, () =>
      this.openDocker(target, options, signal, run),
    );
  }

  private async openDocker<T>(
    target: SshTarget,
    options: DockerOptions,
    signal: AbortSignal,
    run: (engine: DockerEngine) => Promise<T>,
  ): Promise<T> {
    if (!target.credentialId || !target.hostKeyFingerprint)
      throw new SshExecutionError('Docker 连接需要 SSH 凭据和已确认的主机指纹');
    signal.throwIfAborted();
    const secret = await this.credentials.decrypt(target.credentialId, target.credentialNonce);
    signal.throwIfAborted();
    const socketPath = target.dockerSocketPath ?? '/var/run/docker.sock';
    const client = new Client();
    const single = options.singleConnection === true;
    const agent = new Agent({ keepAlive: single, maxSockets: single ? 1 : 4 });
    let opened = false;
    if (single) {
      // SSH channels are Duplex streams without TCP ref/unref or setKeepAlive.
      agent.keepSocketAlive = (channel) => !channel.destroyed;
      agent.reuseSocket = (_channel, request) => {
        request.reusedSocket = true;
      };
    }
    agent.createConnection = (_options, callback) => {
      if (single && opened) {
        callback!(new SshExecutionError('已核验的 Docker 连接中断，请重新确认目标'), undefined!);
        return;
      }
      opened = true;
      client.openssh_forwardOutStreamLocal(socketPath, (error, channel) => {
        if (error) callback!(forwardError(error), channel as unknown as Socket);
        else callback!(null, channel as unknown as Socket);
      });
      return undefined;
    };
    let mismatch = false;
    let abort: (() => void) | undefined;
    return new Promise<T>((resolve, reject) => {
      signal.throwIfAborted();
      abort = () => reject(signal.reason);
      signal.addEventListener('abort', abort, { once: true });
      client.on('error', (error) =>
        reject(
          mismatch
            ? new SshHostKeyMismatchError()
            : new DockerAccessError(
                error.level === 'client-authentication' ? 'SSH_AUTH' : 'SSH_UNAVAILABLE',
              ),
        ),
      );
      client.once('close', () => reject(new SshExecutionError('Docker SSH 连接中断')));
      client.once('ready', () => {
        const engine = new DockerEngine({ agent }, signal, () => ({
          socket: socketPath,
          target: {
            host: target.host, username: target.username, port: target.port,
            hostKeyFingerprint: target.hostKeyFingerprint!,
          },
          credential: secret,
        }));
        void engine
          .negotiate()
          .then(() => run(engine))
          .then(resolve, reject);
      });
      client.connect({
        host: target.host,
        port: target.port,
        username: target.username,
        readyTimeout: Math.min(15000, options.timeout * 1000),
        hostVerifier: (key: Buffer) =>
          !(mismatch = !fingerprintMatches(key, target.hostKeyFingerprint!)),
        ...(secret.privateKey
          ? { privateKey: secret.privateKey, passphrase: secret.passphrase }
          : { password: secret.password }),
      });
    }).finally(async () => {
      if (abort) signal.removeEventListener('abort', abort);
      agent.destroy();
      client.end();
    });
  }

  async inspectHostKey(endpoint: Pick<SshTarget, 'host' | 'port'>): Promise<SshHostKey> {
    return new Promise((resolve, reject) => {
      const client = new Client();
      let observed: SshHostKey | undefined;
      let settled = false;
      const finish = () => {
        if (settled) return;
        settled = true;
        clearTimeout(timer);
        client.destroy();
        if (observed) resolve(observed);
        else reject(new SshExecutionError('未能读取 SSH 主机指纹，请检查连接地址、端口和网络'));
      };
      const timer = setTimeout(finish, 8_000);
      client.on('error', finish);
      client.once('close', finish);
      try {
        client.connect({
          ...endpoint,
          username: 'host-key-probe',
          readyTimeout: 8_000,
          hostVerifier: (key: Buffer) => {
            // The host key type is the first SSH string in the public-key blob.
            if (key.length < 4) return false;
            const length = key.readUInt32BE(0);
            if (!length || length > 128 || length > key.length - 4) return false;
            const algorithm = key.subarray(4, length + 4).toString('latin1');
            if (/^[\w@.+-]+$/.test(algorithm)) {
              observed = {
                algorithm,
                fingerprint: `SHA256:${createHash('sha256').update(key).digest('base64').replace(/=+$/, '')}`,
              };
            }
            // Stop key exchange before user authentication. This probe has no credential.
            return false;
          },
        });
      } catch {
        finish();
      }
    });
  }

  async execute(
    target: SshTarget,
    command: string,
    options: SshOptions,
  ): Promise<{ exitCode: number; signal?: string; stdout?: string }> {
    if (!target.hostKeyFingerprint)
      throw new SshExecutionError('服务器尚未配置已确认的 SSH SHA256 主机指纹');
    if (options.signal?.aborted) throw new SshExecutionError('任务已取消', 'CANCELLED');
    if (!target.credentialId) throw new SshExecutionError('服务器尚未关联 SSH 凭据');
    const secret = await this.credentials.decrypt(target.credentialId, target.credentialNonce);
    const environment = options.variables
      ? await resolveExecutionVariables(this.credentials, options.variables)
      : undefined;
    if (options.signal?.aborted) throw new SshExecutionError('任务已取消', 'CANCELLED');
    const secretValues = [
      ...Object.values(secret),
      ...(options.secrets ?? []),
      ...(environment?.secrets ?? []),
    ];
    const exports = environment
      ? Object.entries(environment.values)
          .map(([key, value]) => `export ${key}=${shellQuote(value)}`)
          .join('\n') + '\n'
      : undefined;
    // Send variable values on the SSH channel so remote process arguments stay free of secrets.
    if (exports !== undefined && options.interactiveInput)
      throw new SshExecutionError('交互命令不能写入运行变量');
    if (options.stdin !== undefined && (options.interactiveInput || exports !== undefined))
      throw new SshExecutionError('标准输入不能同时用于交互或运行变量');
    const script = options.interactiveInput && !options.handshake
      ? `stty -echo 2>/dev/null || true\n${command}`
      : exports === undefined ? command : `. /dev/stdin || exit $?\n${command}`;
    return new Promise((resolve, reject) => {
      const client = new Client();
      let channel: ClientChannel | undefined;
      let execRequested = false;
      let settled = false;
      let hostKeyRejected = false;
      const inputChannel = new AbortController();
      let outputBytes = 0;
      const outputLimit = 5 * 1024 * 1024;
      let stdout = options.captureStdout ? '' : undefined;
      const decoders = { stdout: new StringDecoder('utf8'), stderr: new StringDecoder('utf8') };
      const redactors = {
        stdout: new SecretRedactor(secretValues),
        stderr: new SecretRedactor(secretValues),
      };
      let handshake=options.handshake;
      let line='';
      const emit = (data: Buffer, stream: 'stdout' | 'stderr') => {
        outputBytes += data.length;
        if (outputBytes > outputLimit) {
          finish(
            new SshExecutionError(
              '输出超过 5 MiB 限制，已终止连接；请核查远程执行状态',
              'NEEDS_ATTENTION',
            ),
          );
          return;
        }
        const decoded = decoders[stream].write(data);
        if(handshake && stream==='stdout'){
          line+=decoded;
          const end=line.indexOf('\n');
          if(end>=0){
            if(line.slice(0,end).replace(/\r$/,'')!==handshake.line){
              finish(new SshExecutionError('远端命令握手响应无效'));
              return;
            }
            handshake.onReady();handshake=undefined;line='';
          }else if(line.length>handshake.line.length+1){
            finish(new SshExecutionError('远端命令握手响应过长'));
            return;
          }
        }
        if (stream === 'stdout' && stdout !== undefined) stdout += decoded;
        const text = redactors[stream].write(decoded);
        try {
          if (text) options.onData?.(text, stream);
        } catch {
          finish(
            new SshExecutionError('任务日志写入失败，远程执行结果需要核查', 'NEEDS_ATTENTION'),
          );
        }
      };
      const flush = (): Error | undefined => {
        for (const stream of ['stdout', 'stderr'] as const) {
          const decoded = decoders[stream].end();
          if (stream === 'stdout' && stdout !== undefined) stdout += decoded;
          const text = redactors[stream].write(decoded) + redactors[stream].end();
          try {
            if (text) options.onData?.(text, stream);
          } catch {
            return new SshExecutionError(
              '任务日志写入失败，远程执行结果需要核查',
              'NEEDS_ATTENTION',
            );
          }
        }
        return undefined;
      };
      const finish = (error?: Error, result?: { exitCode: number; signal?: string }) => {
        if (settled) return;
        settled = true;
        inputChannel.abort();
        clearTimeout(timer);
        options.signal?.removeEventListener('abort', cancel);
        const finalError = error ?? flush();
        if (error) flush();
        if (finalError && channel) {
          try {
            channel.signal('TERM');
          } catch {
            /* already closed */
          }
        }
        channel?.close();
        client.end();
        if (finalError) reject(finalError);
        else resolve({ ...(result ?? { exitCode: 0 }), ...(stdout !== undefined && { stdout }) });
      };
      const cancel = () =>
        finish(new SshExecutionError('任务取消；远程进程可能需要人工确认已停止', 'CANCELLED'));
      const timer = setTimeout(
        () =>
          finish(
            new SshExecutionError(
              execRequested ? 'SSH 命令执行超时，请核查远程进程状态' : 'SSH 建立连接超时，命令未下发',
              'TIMED_OUT',
              execRequested ? 'DISPATCHED' : 'CONNECTION',
            ),
          ),
        options.timeout * 1000,
      );
      options.signal?.addEventListener('abort', cancel, { once: true });
      const config: ConnectConfig = {
        host: target.host,
        port: target.port,
        username: target.username,
        readyTimeout: Math.min(options.timeout * 1000, 15_000),
        hostVerifier: (key: Buffer) => {
          hostKeyRejected = !fingerprintMatches(key, target.hostKeyFingerprint!);
          return !hostKeyRejected;
        },
        keepaliveInterval: 10_000,
        keepaliveCountMax: 3,
      };
      if (secret.privateKey) {
        config.privateKey = secret.privateKey;
        config.passphrase = secret.passphrase;
      } else if (secret.password) config.password = secret.password;
      else {
        finish(new SshExecutionError('所选凭据不包含 SSH 密码或私钥'));
        return;
      }
      client.on('ready', () => {
        if (settled) {
          client.end();
          return;
        }
        execRequested = true;
        client.exec(script, options.interactiveInput && !options.handshake ? { pty: { term: 'dumb' } } : {}, (error, stream) => {
          if (error) {
            finish(new SshExecutionError(redactText(error.message, secretValues), 'NEEDS_ATTENTION'));
            return;
          }
          if (settled) {
            stream.close();
            return;
          }
          channel = stream;
          stream.on('data', (data: Buffer) => emit(data, 'stdout'));
          stream.stderr.on('data', (data: Buffer) => emit(data, 'stderr'));
          stream.on('error', (err: Error) =>
            finish(new SshExecutionError(redactText(err.message, secretValues), 'NEEDS_ATTENTION')),
          );
          stream.on('close', (code: number | null, signal?: string) => {
            if (typeof code === 'number' || signal)
              finish(undefined, { exitCode: code ?? 128, signal });
            else
              finish(
                new SshExecutionError(
                  'SSH 未返回命令退出状态，远程执行结果未知',
                  'NEEDS_ATTENTION',
                ),
              );
          });
          if (exports !== undefined) stream.end(exports);
          else if (options.stdin !== undefined) stream.end(options.stdin);
          if (options.interactiveInput)
            void options.interactiveInput(
              (line) => new Promise<void>((resolve, reject) => {
                if (inputChannel.signal.aborted) return reject(new Error('SSH 输入通道已关闭'));
                stream.write(line, (writeError) => writeError ? reject(writeError) : resolve());
              }),
              inputChannel.signal,
            ).catch(() => {
              if (!inputChannel.signal.aborted)
                finish(new SshExecutionError('SSH 交互输入发送失败，请核查远程状态', 'NEEDS_ATTENTION'));
            });
        });
      });
      client.on('error', (error: Error) =>
        finish(
          hostKeyRejected
            ? new SshHostKeyMismatchError(execRequested ? 'NEEDS_ATTENTION' : 'FAILED')
            : new SshExecutionError(
                redactText(error.message, secretValues),
                execRequested ? 'NEEDS_ATTENTION' : 'FAILED',
                execRequested
                  ? undefined
                  : (error as Error & { level?: string }).level === 'client-authentication'
                    ? 'AUTHENTICATION'
                    : 'CONNECTION',
              ),
        ),
      );
      client.on('close', () => {
        if (!settled)
          finish(
            hostKeyRejected
              ? new SshHostKeyMismatchError(execRequested ? 'NEEDS_ATTENTION' : 'FAILED')
              : new SshExecutionError(
                  execRequested ? 'SSH 连接意外断开，远程执行结果未知' : 'SSH 连接在命令下发前断开',
                  execRequested ? 'NEEDS_ATTENTION' : 'FAILED',
                  execRequested ? undefined : 'CONNECTION',
                ),
          );
      });
      try {
        client.connect(config);
      } catch (error) {
        finish(new SshExecutionError(redactText((error as Error).message, secretValues)));
      }
    });
  }

  async writeFileStream(
    target: SshTarget,
    path: string,
    options: SshOptions,
    write: (stream: Writable) => Promise<void>,
  ) {
    await this.transfer(target, options, async (sftp) => {
      const stream = sftp.createWriteStream(path, { flags: 'wx', mode: 0o600 });
      try {
        await write(stream);
      } finally {
        stream.destroy();
      }
    });
  }
  async readFileStream(
    target: SshTarget,
    path: string,
    options: SshOptions,
    read: (stream: Readable) => Promise<void>,
  ) {
    await this.transfer(target, options, async (sftp) => {
      const stream = sftp.createReadStream(path);
      try {
        await read(stream);
      } finally {
        stream.destroy();
      }
    });
  }

  async upload(
    target: SshTarget,
    localPath: string,
    remotePath: string,
    options: SshOptions,
  ): Promise<void> {
    await this.transfer(
      target,
      options,
      (sftp) =>
        new Promise<void>((resolve, reject) => {
          sftp.fastPut(localPath, remotePath, { mode: 0o600 }, (error) =>
            error ? reject(error) : resolve(),
          );
        }),
    );
  }

  async uploadContent(
    target: SshTarget,
    content: string | Buffer,
    remotePath: string,
    options: SshOptions & { mode?: number },
  ): Promise<void> {
    await this.transfer(
      target,
      options,
      (sftp) =>
        new Promise<void>((resolve, reject) => {
          sftp.writeFile(remotePath, content, { mode: options.mode ?? 0o600 }, (error) =>
            error ? reject(error) : resolve(),
          );
        }),
    );
  }

  async download(
    target: SshTarget,
    remotePath: string,
    localPath: string,
    options: SshOptions,
  ): Promise<void> {
    await this.transfer(
      target,
      options,
      (sftp) =>
        new Promise<void>((resolve, reject) => {
          sftp.fastGet(remotePath, localPath, (error) => (error ? reject(error) : resolve()));
        }),
    );
  }

  async withSftp<T>(target: SshTarget, options: SshOptions, operation: (sftp: SFTPWrapper) => Promise<T>): Promise<T> {
    let result!: T;
    let failure: { error: unknown } | undefined;
    await this.transfer(target, options, async channel => {
      try { result = await operation(channel); }
      catch (error) { failure = { error }; }
    });
    if (failure) throw failure.error;
    return result;
  }

  private async transfer(
    target: SshTarget,
    options: SshOptions,
    operation: (sftp: SFTPWrapper) => Promise<void>,
  ): Promise<void> {
    return this.withFileChannel<SFTPWrapper>(target, options, (client, ready) => client.sftp(ready), operation);
  }

  async withSftpStream(target: SshTarget, options: SshOptions, operation: (channel: ClientChannel) => Promise<void>) {
    return this.withFileChannel<ClientChannel>(target, options, (client, ready) => client.subsys('sftp', ready), operation);
  }

  private async withFileChannel<T extends { end(): unknown }>(
    target: SshTarget,
    options: SshOptions,
    open: (client: Client, ready: (error: Error | undefined, channel: T) => void) => void,
    operation: (channel: T) => Promise<void>,
  ): Promise<void> {
    if (!target.credentialId || !target.hostKeyFingerprint)
      throw new SshExecutionError('SFTP 需要 SSH 凭据和已确认的主机指纹');
    if (options.signal?.aborted) throw new SshExecutionError('传输已取消', 'CANCELLED');
    const secret = await this.credentials.decrypt(target.credentialId, target.credentialNonce);
    if (options.signal?.aborted) throw new SshExecutionError('传输已取消', 'CANCELLED');
    return new Promise<void>((resolve, reject) => {
      const client = new Client();
      let sftp: T | undefined;
      let settled = false;
      let hostKeyRejected = false;
      const finish = (error?: Error) => {
        if (settled) return;
        settled = true;
        clearTimeout(timer);
        options.signal?.removeEventListener('abort', abort);
        sftp?.end();
        client.end();
        if (error) reject(error);
        else resolve();
      };
      const abort = () => finish(new SshExecutionError('SFTP 传输已取消', 'CANCELLED'));
      const timer = setTimeout(
        () => finish(new SshExecutionError('SFTP 传输超时', 'TIMED_OUT')),
        options.timeout * 1000,
      );
      options.signal?.addEventListener('abort', abort, { once: true });
      client.on('ready', () =>
        open(client, (error, channel) => {
          if (settled) {
            channel?.end();
            return;
          }
          if (error) {
            finish(new SshExecutionError('SFTP 子系统启动失败'));
            return;
          }
          sftp = channel;
          void operation(channel).then(
            () => finish(),
            (error) => finish(error instanceof SshExecutionError ? error : new SshExecutionError('SFTP 文件传输失败，请检查路径和权限')),
          );
        }),
      );
      client.on('error', () =>
        finish(
          hostKeyRejected
            ? new SshHostKeyMismatchError(sftp ? 'NEEDS_ATTENTION' : 'FAILED')
            : new SshExecutionError('SFTP 连接失败，请检查主机指纹和凭据'),
        ),
      );
      client.on('close', () => {
        if (!settled)
          finish(
            hostKeyRejected
              ? new SshHostKeyMismatchError(sftp ? 'NEEDS_ATTENTION' : 'FAILED')
              : new SshExecutionError('SFTP 连接意外中断'),
          );
      });
      try {
        client.connect({
          host: target.host,
          port: target.port,
          username: target.username,
          readyTimeout: Math.min(options.timeout * 1000, 15000),
          hostVerifier: (key: Buffer) => {
            hostKeyRejected = !fingerprintMatches(key, target.hostKeyFingerprint!);
            return !hostKeyRejected;
          },
          ...(secret.privateKey
            ? { privateKey: secret.privateKey, passphrase: secret.passphrase }
            : { password: secret.password }),
        });
      } catch {
        finish(new SshExecutionError('SFTP 连接启动失败'));
      }
    });
  }

  async probe(target: SshTarget): Promise<{ exitCode: number; output: string }> {
    let output = '';
    const result = await this.execute(target, serverProbeCommand, {
      timeout: 15,
      onData: (text, stream) => {
        if (stream === 'stdout' && output.length < 8192)
          output += text.slice(0, 8192 - output.length);
      },
    });
    return { ...result, output };
  }
}
