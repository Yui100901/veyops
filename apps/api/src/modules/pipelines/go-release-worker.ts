import { spawn } from 'node:child_process';
import { isAbsolute } from 'node:path';
import { createInterface } from 'node:readline';

export class ReleaseWorkerError extends Error {
  constructor(
    message: string,
    readonly uncertain = false,
  ) {
    super(message);
  }
}

type Step = { check: number; attempt: number };
type Message<T> = Partial<Step> & {
  done?: boolean;
  outcome?: string;
  value?: T;
  error?: string;
  uncertain?: boolean;
};
type Operation =
  | 'runtime-version'
  | 'file-version'
  | 'lock-plan'
  | 'gate'
  | 'profile'
  | 'scope'
  | 'policy'
  | 'target-check'
  | 'http-health'
  | 'observe'
  | 'health'
  | 'compose'
  | 'compose-health';

// JSON travels through an anonymous pipe. Only the operation name is passed on argv.
export async function releaseWorker<T>(
  mode: Operation,
  input: unknown,
  signal?: AbortSignal,
  next?: (step: Step) => Promise<'pass' | 'unhealthy' | 'unknown'>,
): Promise<T> {
  const binary = process.env.VEYOPS_RELEASE_GO_BINARY;
  if (!binary || !isAbsolute(binary)) throw new Error('Go 发布程序需要使用绝对路径');
  signal?.throwIfAborted();
  const child = spawn(binary, ['release-worker', mode], {
    windowsHide: true,
    stdio: ['pipe', 'pipe', 'pipe'],
  });
  const finished = new Promise<number | null>((resolve) => {
    child.once('error', () => resolve(null));
    child.once('close', resolve);
  });
  child.stderr.resume();
  child.stdin.on('error', () => {}); // A helper can exit before an in-flight write.
  const cancel = () => {
    if (mode === 'compose') child.stdin.end('{"cancel":true}\n');
    else child.kill();
  };
  signal?.addEventListener('abort', cancel, { once: true });
  const timer =
    mode === 'health'
      ? undefined
      : setTimeout(
          () => child.kill('SIGKILL'),
          mode.startsWith('compose') || mode === 'http-health'
            ? 735_000
            : mode === 'file-version' || mode === 'runtime-version'
              ? 25_000
              : 10_000,
        );
  let result: Message<T> | undefined;
  try {
    const lines = createInterface({ input: child.stdout, crlfDelay: Infinity });
    child.stdin.write(JSON.stringify(input) + '\n');
    for await (const line of lines) {
      const msg: Message<T> = JSON.parse(line);
      if (typeof msg.check === 'number' && next && typeof msg.attempt === 'number') {
        const outcome = await next({ check: msg.check, attempt: msg.attempt });
        child.stdin.write(JSON.stringify({ outcome }) + '\n');
      } else result = msg;
    }
    const code = await finished;
    if (result?.uncertain)
      throw new ReleaseWorkerError(result.error || 'Compose 恢复结果未知', true);
    if (code !== 0 || !result)
      throw new ReleaseWorkerError('Go 发布程序未返回完整结果', mode === 'compose');
    signal?.throwIfAborted();
    if (result.error) throw new ReleaseWorkerError(result.error);
    if (result.done && ['pass', 'unhealthy', 'unknown'].includes(result.outcome ?? ''))
      return result.outcome as T;
    if (!Object.hasOwn(result, 'value'))
      throw new ReleaseWorkerError('Go 发布结果无效', mode === 'compose');
    return result.value as T;
  } finally {
    clearTimeout(timer);
    signal?.removeEventListener('abort', cancel);
    child.stdin.end();
    if (child.exitCode === null && child.signalCode === null) child.kill();
  }
}
