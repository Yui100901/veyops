const assert = require('node:assert/strict');
const { execFileSync, spawn } = require('node:child_process');
const { once } = require('node:events');
const { createServer } = require('node:net');
const { setTimeout: delay } = require('node:timers/promises');

async function workerGateway(
  binary,
  upstream,
  modules = 'servers,operation-plans,task-logs,config-file-results,command-input',
) {
  // Serve alone does not migrate. Prepare the fixture once, outside crash/restart loops.
  execFileSync(binary, ['migrate']);
  const socket = createServer().listen(0, '127.0.0.1');
  await once(socket, 'listening');
  const port = socket.address().port;
  await new Promise((resolve) => socket.close(resolve));
  const origin = 'http://127.0.0.1:' + port;
  let child, exited;
  async function start() {
    child = spawn(binary, ['serve'], {
      env: {
        ...process.env,
        PORT: String(port),
        HOST: '127.0.0.1',
        TS_UPSTREAM: upstream,
        TASK_EXECUTOR: 'go',
        WORKER_ENABLED: 'true',
        GO_CONTROL_MODULES: modules,
      },
      stdio: ['ignore', 'ignore', 'inherit'],
    });
    exited = once(child, 'exit');
    for (let i = 0; i < 100; i++) {
      if (child.exitCode !== null || child.signalCode)
        throw Error('Go worker exited before readiness');
      const ready = await fetch(origin + '/readyz/worker').catch(() => undefined);
      if (ready?.ok && (await ready.json()).ready) return;
      await delay(100);
    }
    await stop();
    assert.fail('Go worker readiness timeout');
  }
  async function stop(signal = 'SIGTERM') {
    if (!child) return;
    if (child.exitCode === null && !child.signalCode) child.kill(signal);
    await exited;
    child = undefined;
  }
  await start();
  return {
    origin,
    start,
    stop,
    get pid() {
      return child?.pid;
    },
  };
}
module.exports = { workerGateway };
