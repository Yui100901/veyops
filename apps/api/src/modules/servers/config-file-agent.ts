import { existsSync, readFileSync } from 'node:fs';
import { join } from 'node:path';
import { workspaceRoot } from '../../core/config';

// Both runtimes ship the same descriptor-relative, compare-and-swap file helper.
const bundled = join(__dirname, 'config-file-agent.py');
export const configFileAgent = readFileSync(
  existsSync(bundled) ? bundled : join(workspaceRoot, 'internal/configfile/agent.py'),
  'utf8',
);
