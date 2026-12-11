import { shellQuote } from '../pipelines/pipeline.validation';
import type { ProbeObservation } from './address-probe.types';
import { existsSync, readFileSync } from 'node:fs';
import { join } from 'node:path';
import { workspaceRoot } from '../../core/config';

const bundled = join(__dirname, 'remote.py');
const remoteProbe = readFileSync(
  existsSync(bundled) ? bundled : join(workspaceRoot, 'internal/addressprobe/remote.py'),
  'utf8',
);

export function remoteProbeCommand(url: URL, diagnostic = false) {
  const encoded = Buffer.from(url.href, 'ascii').toString('base64');
  return (
    'python3 -I -c ' +
    shellQuote(remoteProbe) +
    ' ' +
    shellQuote(encoded) +
    (diagnostic ? ' trace' : '')
  );
}

export function parseRemoteProbe(
  stdout: string | undefined,
  tls: boolean,
): ProbeObservation | undefined {
  if (!stdout || stdout.length > 1024) return;
  let row;
  try {
    row = JSON.parse(stdout);
  } catch {
    return;
  }
  if (!row || typeof row !== 'object') return;
  const { status, category, httpStatus, latencyMs, certExpiresAt } = row;
  const response =
    typeof httpStatus === 'number' &&
    Number.isInteger(httpStatus) &&
    httpStatus >= 100 &&
    httpStatus <= 599;
  const allowed =
    status === 'UP'
      ? category === 'OK' && response && httpStatus >= 200 && httpStatus < 400
      : status === 'DOWN'
        ? (category === 'HTTP' && response && (httpStatus === 101 || httpStatus >= 400)) ||
          (httpStatus === null &&
            (category === 'NETWORK' || category === 'TIMEOUT' || (tls && category === 'TLS')))
        : status === 'UNKNOWN' && category === 'POLICY' && httpStatus === null;
  if (
    !allowed ||
    !Number.isSafeInteger(latencyMs) ||
    latencyMs < 0 ||
    (certExpiresAt !== null &&
      (!tls || category === 'TLS' || !Number.isSafeInteger(certExpiresAt) || certExpiresAt <= 0))
  )
    return;
  return { status, category, httpStatus, latencyMs, certExpiresAt };
}
