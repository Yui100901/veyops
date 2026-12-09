import { createHash } from 'node:crypto';
import type { SshTarget } from '../ssh/ssh.service';

export function dockerEndpointKey(t: SshTarget) {
  return createHash('sha256')
    .update(
      JSON.stringify([
        t.id,
        t.host,
        t.port,
        t.username,
        t.hostKeyFingerprint,
        t.credentialId,
        t.credentialNonce,
        t.dockerSocketPath ?? '/var/run/docker.sock',
      ]),
    )
    .digest('hex');
}
