import { existsSync, readFileSync } from 'node:fs';
import { join } from 'node:path';
import { workspaceRoot } from '../../core/config';

function source(name: string, path: string) {
  const bundled = join(__dirname, name);
  return readFileSync(existsSync(bundled) ? bundled : join(workspaceRoot, path), 'utf8');
}
const identity = source('mount-identity.py', 'internal/mountscan/identity.py');
const withIdentity = (template: string) =>
  template.replace('# VEYOPS_MOUNT_IDENTITY', () => identity);
export const mountDiskScan = withIdentity(
  source('mount-disk-scan.py', 'internal/mountscan/scan.py'),
);
export const linuxMonitorCommand = withIdentity(
  source('linux_metrics.sh', 'internal/control/linux_metrics.sh'),
);
