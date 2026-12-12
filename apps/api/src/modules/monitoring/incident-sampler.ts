import { existsSync, readFileSync } from 'node:fs';
import { join } from 'node:path';
import { workspaceRoot } from '../../core/config';
import { shellQuote } from '../pipelines/pipeline.validation';

const bundled = join(__dirname, 'incident-sampler.py');
export const incidentSampler = readFileSync(
  existsSync(bundled) ? bundled : join(workspaceRoot, 'internal/hostsnapshot/proc.py'),
  'utf8',
);
export const incidentCommand = 'exec python3 -I -S -c ' + shellQuote(incidentSampler);
