import { spawn } from 'node:child_process';
import { isAbsolute } from 'node:path';
import { createInterface } from 'node:readline';
import { StringDecoder } from 'node:string_decoder';
import { SecretRedactor } from '../ssh/secret-redactor';

export class WorkspaceCommandError extends Error {
  constructor(
    message: string,
    readonly uncertain: boolean,
  ) {
    super(message);
  }
}

type Source = 'stdout' | 'stderr';
export async function goWorkspaceCommand(
  input: object,
  options: {
    timeout: number;
    signal: AbortSignal;
    secrets: string[];
    onData: (text: string, source: Source) => void;
  },
) {
  const binary = process.env.VEYOPS_WORKSPACE_COMMAND_GO_BINARY;
  if (!binary || !isAbsolute(binary)) throw Error('工作区执行程序需要绝对路径');
  const signal = AbortSignal.any([options.signal, AbortSignal.timeout(options.timeout * 1000)]);
  signal.throwIfAborted();
  const child = spawn(binary, ['workspace-command'], {
    stdio: ['pipe', 'pipe', 'ignore'],
    windowsHide: true,
  });
  const finished = new Promise<number | null>((resolve, reject) => {
    child.once('error', reject);
    child.once('close', resolve);
  });
  // Closing the control pipe cancels execution and allows owned containers to be removed.
  let killTimer: NodeJS.Timeout | undefined;
  function cancel() {
    child.stdin.end();
    killTimer ??= setTimeout(() => child.kill('SIGKILL'), 35_000);
  }
  signal.addEventListener('abort', cancel, { once: true });
  child.stdin.on('error', () => {});
  const logs = { stdout: '', stderr: '' };
  const decoders = { stdout: new StringDecoder('utf8'), stderr: new StringDecoder('utf8') };
  const redactors = {
    stdout: new SecretRedactor(options.secrets),
    stderr: new SecretRedactor(options.secrets),
  };
  function emit(source: Source, text: string) {
    if (text) {
      logs[source] += text;
      options.onData(text, source);
    }
  }
  let exitCode: number | undefined, failure: WorkspaceCommandError | undefined;
  async function receive() {
    let bytes = 0;
    for await (const line of createInterface({ input: child.stdout, crlfDelay: Infinity })) {
      const row = JSON.parse(line);
      if (row.stream === 'stdout' || row.stream === 'stderr') {
        const source: Source = row.stream;
        const data = Buffer.from(row.data, 'base64');
        bytes += data.length;
        if (bytes > 5 * 1024 * 1024) throw Error('工作区输出超出限制');
        emit(source, redactors[source].write(decoders[source].write(data)));
      } else if (typeof row.error === 'string')
        failure = new WorkspaceCommandError(row.error, row.uncertain === true);
      else if (Number.isInteger(row.code)) exitCode = row.code;
      else throw Error('工作区执行回执无效');
    }
    for (const source of ['stdout', 'stderr'] as const)
      emit(source, redactors[source].write(decoders[source].end()) + redactors[source].end());
  }
  try {
    child.stdin.write(JSON.stringify({ ...input, timeout: options.timeout }) + '\n');
    const [status] = await Promise.all([finished, receive()]);
    if (failure?.uncertain) throw failure;
    signal.throwIfAborted();
    if (failure) throw failure;
    if (status !== 0 || exitCode === undefined)
      throw new WorkspaceCommandError('没有收到工作区脚本退出状态', true);
    return { exitCode, ...logs };
  } finally {
    signal.removeEventListener('abort', cancel);
    cancel();
    try {
      await finished;
    } finally {
      clearTimeout(killTimer);
    }
  }
}
