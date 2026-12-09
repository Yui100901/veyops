import type { SshOptions } from './ssh.service';

// Keep the remote flock alive until the operation finishes. A lost holder cancels the operation.
export async function withRemoteLock<T>(
  signal: AbortSignal,
  marker: string,
  hold: (
    io: Pick<SshOptions, 'handshake' | 'interactiveInput'>,
  ) => Promise<{ exitCode: number | null; signal?: string | null }>,
  work: (signal: AbortSignal) => Promise<T>,
) {
  signal.throwIfAborted();
  const lost = new AbortController();
  let entered!: () => void, release!: () => void;
  const acquired = new Promise<void>((r) => {
    entered = r;
  });
  const finished = new Promise<void>((r) => {
    release = r;
  });
  const holding = hold({
    handshake: { line: marker, onReady: entered },
    interactiveInput: async (write) => {
      await finished;
      await write('release\n');
    },
  })
    .then((result) => {
      if (result.exitCode !== 0 || result.signal) throw Error('远程操作锁已中断');
    })
    .finally(() => lost.abort());
  try {
    await Promise.race([
      acquired,
      holding.then(() => {
        throw Error('未取得远程操作锁');
      }),
    ]);
    const result = await work(AbortSignal.any([lost.signal, signal]));
    release();
    await holding;
    return result;
  } finally {
    release();
    await holding.catch(() => undefined);
  }
}
