import { SshService, type SshTarget } from '../../infrastructure/ssh/ssh.service';
import type { DockerEngine } from '../../infrastructure/docker/engine';
import { shellQuote } from '../pipelines/pipeline.validation';

// Existing archive writers use flock on this same directory. Keep the SSH input channel
// open throughout the Engine request so those writers and API mutations remain serialized.
const lockCommand =
  'bash -eu -c ' +
  shellQuote(
    [
      'lock="$HOME/.veyops/artifacts"',
      '[[ "$(realpath -m -- "$lock")" == "$lock" ]]',
      'mkdir -p -- "$lock"',
      'exec 9<"$lock"',
      'flock -x 9',
      'echo VEYOPS_IMAGE_LOCKED',
      'read -r done',
      '[[ "$done" == release ]]',
    ].join('\n'),
  );

export async function withImageLock<T>(
  ssh: SshService,
  target: SshTarget,
  signal: AbortSignal,
  work: (engine: DockerEngine) => Promise<T>,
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
  let buffer = '';
  const holding = ssh
    .execute(target, lockCommand, {
      signal,
      timeout: 3600,
      onData(text, stream) {
        if (stream !== 'stdout') return;
        buffer = (buffer + text).slice(-1024);
        if (/(?:^|\n)VEYOPS_IMAGE_LOCKED\r?\n/.test(buffer)) entered();
      },
      interactiveInput: async (write) => {
        await finished;
        await write('release\n');
      },
    })
    .then((result) => {
      if (result.exitCode !== 0 || result.signal) throw Error('镜像操作锁已中断');
    })
    .finally(() => lost.abort());
  try {
    await Promise.race([
      acquired,
      holding.then(() => {
        throw Error('未取得镜像操作锁');
      }),
    ]);
    const result = await ssh.withDocker(
      target,
      { timeout: 3600, signal: AbortSignal.any([lost.signal, signal]) },
      work,
    );
    release();
    await holding;
    return result;
  } finally {
    release();
    await holding.catch(() => undefined);
  }
}
