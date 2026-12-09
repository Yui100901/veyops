import { withRemoteLock } from '../../infrastructure/ssh/operation-lock';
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
  singleConnection = false,
) {
  return withRemoteLock(
    signal,
    'VEYOPS_IMAGE_LOCKED',
    (io) => ssh.execute(target, lockCommand, { signal, timeout: 3600, ...io }),
    (active) => ssh.withDocker(target, { timeout: 3600, signal: active, singleConnection }, work),
  );
}
