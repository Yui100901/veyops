import { existsSync, readFileSync } from 'node:fs';
import { join } from 'node:path';
import { workspaceRoot } from '../../core/config';

const bundled = join(__dirname, 'mount-disk-scan.py');
export const mountDiskScan = readFileSync(
  existsSync(bundled) ? bundled : join(workspaceRoot, 'internal/mountscan/scan.py'),
  'utf8',
);
