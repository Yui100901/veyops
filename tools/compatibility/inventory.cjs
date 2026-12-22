// Check the human-readable map against both implementations. Works from a
// clean source tree without a checkout of the frozen version or legacy npm ci.
const assert = require('node:assert/strict');
const { readFileSync, readdirSync, statSync } = require('node:fs');
const { resolve } = require('node:path');
process.chdir(resolve(__dirname, '../..'));
const read = (file) => readFileSync(file, 'utf8');
const files = (dir, pattern) =>
  readdirSync(dir, { recursive: true })
    .map((name) => name.replaceAll('\\', '/'))
    .filter((name) => !name.split('/').some((p) => ['node_modules', 'dist'].includes(p)))
    .filter((name) => pattern.test(name))
    .map((name) => dir + '/' + name)
    .sort();

const go = new Set();
for (const file of files('internal', /_test\.go$/))
  for (const m of read(file).matchAll(/^func ([tT]est\w+)\(/gm)) go.add(m[1]);

const paths = new Set();
const tests = new Set();
for (const line of read('docs/legacy-validation.md').split('\n')) {
  const match = /^\|\s*`([^`]+)`\s*\|\s*([^|]+)\|/.exec(line);
  if (!match) continue;
  const [, name, refs] = match;
  if (name.endsWith('.test.ts')) {
    const file = 'apps/api/src/' + name;
    assert(!tests.has(file), 'Duplicate mapping ' + file);
    tests.add(file);
    const coverage = [...refs.matchAll(/`([^`]+)`/g)].map((m) => m[1]);
    assert(coverage.length, 'Missing coverage ' + file);
    for (const ref of coverage) {
      if (ref.startsWith('tools/')) assert(statSync(ref).isFile(), ref);
      else assert(go.has(ref), name + ' missing Go assertion ' + ref);
    }
  } else if (/^(tools\/|apps\/|\.github\/|Dockerfile|docker-compose|package\.json)/.test(name)) {
    assert(!paths.has(name), 'Duplicate consumer ' + name);
    assert(statSync(name).isFile(), 'Stale consumer ' + name);
    paths.add(name);
  }
}
assert.deepEqual(
  [...tests].sort(),
  files('apps/api/src', /\.test\.ts$/),
  'Review unmapped, removed or renamed legacy tests',
);
const legacy =
  /apps\/api|@veyops\/api|@nestjs|better-sqlite3|kysely|reflect-metadata|\.nest\b|compat:(build|lint|test)|TASK_EXECUTOR.{0,12}\bts\b|legacy-refusal|tsWorker\b/i;
const consumers = [
  ...files('tools', /\.(?:[cm]?js|ts|sh|py)$/),
  ...files('.github/workflows', /\.ya?ml$/),
  'package.json',
  'apps/api/package.json',
  'Dockerfile.nest',
  'docker-compose.nest.yml',
];
for (const file of consumers) {
  if (file === 'tools/compatibility/inventory.cjs') continue;
  if (legacy.test(read(file))) assert(paths.has(file), 'Unmapped old host reference ' + file);
}
const root = JSON.parse(read('package.json'));
assert.deepEqual([...root.workspaces].sort(), ['apps/agent', 'apps/web']);
for (const script of ['dev', 'start', 'build', 'db:migrate', 'test', 'lint']) {
  assert(root.scripts[script] && !legacy.test(root.scripts[script]), 'Check default ' + script);
}
assert(!root.scripts['start:worker']);
const lock = JSON.parse(read('package-lock.json'));
for (const name of Object.keys(lock.packages))
  assert(
    !/(?:^|\/)(?:apps\/api|@nestjs|better-sqlite3|kysely)(?:\/|$)/.test(name),
    'Unexpected legacy install ' + name,
  );
assert(!legacy.test(read('Dockerfile')), 'Check default release image');
assert(
  !/apps\/api|Dockerfile\.nest|dist\/worker\.js/.test(read('docker-compose.yml')),
  'Check default Compose',
);
console.log(
  'Verified',
  tests.size,
  'legacy tests and',
  paths.size,
  'consumers against current sources',
);
