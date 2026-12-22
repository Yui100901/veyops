// Source-checkout commands. Published hosts run the Go binary directly.
const { spawn, spawnSync } = require('node:child_process');
const { existsSync, mkdirSync, readFileSync } = require('node:fs');
const { join, resolve } = require('node:path');
const { once } = require('node:events');

const root = resolve(__dirname, '..');
const binary = join(root, 'artifacts', process.platform === 'win32' ? 'veyops.exe' : 'veyops');
const env = process.env;
function run(file, args) {
  const result = spawnSync(file, args, { cwd: root, stdio: 'inherit' });
  if (result.error) throw result.error;
  if (result.status !== 0)
    throw new Error(file + ' exited with ' + (result.signal || result.status));
}

function configure() {
  const file = join(root, '.env');
  if (existsSync(file)) process.loadEnvFile(file);
  if (
    (env.WORKER_ENABLED || 'true') !== 'true' ||
    (env.TASK_EXECUTOR || 'go') !== 'go' ||
    env.COMPOSE_PROFILES?.split(',').some((p) => p.trim() === 'split-worker') ||
    env.TS_UPSTREAM
  ) {
    throw new Error(
      'Stop the old API and Worker and remove legacy executor, proxy and split-worker settings first.',
    );
  }
  env.WORKER_ENABLED = 'true';
  env.TASK_EXECUTOR = 'go';
  env.VEYOPS_AI_AGENT_ENABLED ||= 'false';
  if (!['true', 'false'].includes(env.VEYOPS_AI_AGENT_ENABLED))
    throw new Error('Invalid VEYOPS_AI_AGENT_ENABLED');
  if (!existsSync(binary)) throw new Error('Run npm run build first.');
}

async function serve(dev) {
  // Match secrets.Key in the Go host. Do not migrate or invent a new key
  // when the developer is missing the original installation key.
  const oldKey = resolve(env.DATA_DIR || 'data', 'config', 'encryption.key');
  const key =
    env.ENCRYPTION_KEY ||
    (env.NODE_ENV !== 'production' && existsSync(oldKey)
      ? readFileSync(oldKey, 'utf8').trim()
      : '');
  if (!/^[a-f0-9]{64}$/i.test(key))
    throw new Error('Configure a persistent 64-hex ENCRYPTION_KEY in .env before starting.');
  if (!dev && !existsSync(join(env.WEB_DIST || 'apps/web/dist', 'index.html')))
    throw new Error('React assets missing. Run npm run build first.');
  if (env.VEYOPS_AI_AGENT_ENABLED === 'true') {
    if (dev && !env.VEYOPS_AI_AGENT_ENTRY)
      run(process.execPath, [require.resolve('typescript/bin/tsc'), '-b', 'apps/agent']);
    if (!existsSync(env.VEYOPS_AI_AGENT_ENTRY || 'apps/agent/dist/worker.js'))
      throw new Error('Run npm run build -w apps/agent or configure VEYOPS_AI_AGENT_ENTRY.');
  }
  let vite;
  if (dev) {
    run(binary, ['modules', 'check']);
    run(binary, ['migrate']);
    const { createServer } = await import('vite');
    vite = await createServer({ root: join(root, 'apps/web') });
  }
  const child = spawn(binary, ['serve', '--standalone'], { cwd: root, stdio: 'inherit' });
  const stop = () => {
    if (child.exitCode === null && !child.killed) child.kill('SIGTERM');
  };
  process.once('SIGTERM', stop);
  process.once('SIGINT', stop);
  const done = once(child, 'exit');
  try {
    if (vite) {
      await vite.listen();
      vite.printUrls();
    }
    const [status] = await done;
    process.exitCode = status ?? 1;
  } finally {
    stop();
    await vite?.close();
  }
}

async function main(command) {
  process.chdir(root);
  if (command === 'build') {
    mkdirSync('artifacts', { recursive: true });
    return run('go', ['build', '-mod=readonly', '-o', binary, './cmd/veyops']);
  }
  // Never load a development or production database URL into a test.
  if (command === 'test') {
    env.VEYOPS_TEST_AGENT_ENTRY = resolve('apps/agent/dist/worker.js');
    run('go', ['run', './tools/modules', '-check']);
    if (env.VEYOPS_CHROMIUM_EXECUTABLE) {
      env.VEYOPS_TEST_WEB_DIST = resolve('apps/web/dist');
      env.BROWSER_EXECUTABLE_PATH = env.VEYOPS_CHROMIUM_EXECUTABLE;
      env.PLAYWRIGHT_MODULE = env.VEYOPS_PLAYWRIGHT_MODULE || 'playwright-core';
    }
    const args = ['test', '-timeout', '45m', '-count=1'];
    if (env.CI) args.push('-v');
    args.push('./...');
    if (env.VEYOPS_TEST_POSTGRES_URL)
      return run(process.execPath, ['tools/node-management/test-database.cjs', 'go', ...args]);
    return run('go', args);
  }
  configure();
  if (command === 'migrate') return run(binary, ['migrate']);
  if (command === 'dev' || command === 'start') return serve(command === 'dev');
  throw new Error('Expected dev, build, test, migrate or start.');
}

main(process.argv[2]).catch((error) => {
  console.error(error.message);
  process.exitCode = 1;
});
