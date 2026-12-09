import { strict as assert } from 'node:assert';
import { readFile } from 'node:fs/promises';
import { resolve } from 'node:path';
import test from 'node:test';

test('migrated Docker services do not dispatch Docker command lines', async () => {
  const modules = resolve(__dirname, '../../src/modules');
  const paths = [
    'service-logs/host-runtime-inventory',
    'service-logs/host-log-reader',
    'service-logs/runtime-services.service',
    'service-logs/runtime-observation',
    'service-logs/mount-inventory-collector',
    'monitoring/mount-disk-scan',
    'monitoring/incident-sampler',
    'images/image-operations.service',
    'images/image-operation-commands',
    'images/image-inventory.service',
    'images/image-detail',
    'images/container-create',
    'artifacts/artifact-physical.service',
    'deployments/release-version-observation',
    'deployments/engine-runtime-evidence',
    'deployments/compose-version-evidence',
    'execution-graphs/graph-release-inspection.service',
  ];
  for (const path of paths) {
    const text = await readFile(resolve(modules, path + '.ts'), 'utf8');
    assert.doesNotMatch(
      text,
      /\bdocker\s+(?:ps|compose|image|container|inspect|logs|pull|push|tag|save|load|system\s+dial-stdio)\b|curl\s+--unix-socket|\.run\(\s*['"]docker['"]/,
      path,
    );
  }
});

test('application modules use resource operations instead of dispatching raw Engine requests', async () => {
  const { readdir } = await import('node:fs/promises');
  const root = resolve(__dirname, '../../src/modules');
  for (const file of await readdir(root, { recursive: true })) {
    if (!file.endsWith('.ts')) continue;
    const source = await readFile(resolve(root, file), 'utf8');
    assert.doesNotMatch(source, /\b(?:engine|docker|e)\s*\.\s*(?:json|stream)\s*[<(]/, file);
  }
});
