const { spawnSync } = require('node:child_process');
const { existsSync } = require('node:fs');
const { resolve } = require('node:path');
const binary = resolve(process.env.VEYOPS_BINARY || 'artifacts/veyops');
if (!existsSync(binary) || !existsSync('apps/web/dist/index.html'))
  throw new Error('Run npm run build first.');
const env = {
  ...process.env,
  VEYOPS_BINARY: binary,
  VEYOPS_NODE_BINARY: binary,
  VEYOPS_AGENT_GO_BINARY: binary,
  WEB_DIST: resolve('apps/web/dist'),
  VEYOPS_TEST_WEB_DIST: resolve('apps/web/dist'),
};
for (const [name, ...args] of [
  ['platform/flows.cjs'],
  ['platform/module-catalog.cjs'],
  ['go-wave7/agent-turn-browser.cjs', '--standalone'],
]) {
  const result = spawnSync(process.execPath, ['tools/' + name, ...args], { stdio: 'inherit', env });
  if (result.error) throw result.error;
  if (result.status !== 0)
    throw new Error('Failed ' + name + ' (' + (result.signal || result.status) + ')');
}
