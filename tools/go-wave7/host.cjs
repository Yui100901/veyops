const assert = require('node:assert/strict');
const { spawn } = require('node:child_process');
const { once } = require('node:events');
const net = require('node:net');
const { setTimeout: delay } = require('node:timers/promises');

async function withHost(command, args, env, verify, capture, { crashAfterVerify = false } = {}) {
  let injected = false;
  const socket = net.createServer().listen(0, '127.0.0.1');
  await once(socket, 'listening');
  const port = socket.address().port;
  await new Promise((resolve) => socket.close(resolve));
  const origin = 'http://127.0.0.1:' + port;
  // Direct Go hosts opt in to orderly shutdown on EOF. Keep the signal
  // contract for the frozen Node host and packaged Unix launcher.
  const closeInput = args[0] === 'serve';
  const child = spawn(command, args, {
    env: {
      ...env,
      ...(closeInput && { VEYOPS_SHUTDOWN_ON_STDIN_CLOSE: '1' }),
      HOST: '127.0.0.1',
      PORT: String(port),
      GO_CONTROL_MODULES: 'auth,credentials,task-logs',
      GO_READ_ROUTES: '',
      TS_UPSTREAM: args.includes('--standalone') ? 'invalid-nest-origin' : 'http://127.0.0.1:1',
    },
    stdio: [
      closeInput ? 'pipe' : 'ignore',
      capture ? 'pipe' : 'ignore',
      capture ? 'pipe' : 'inherit',
    ],
  });
  if (capture) {
    child.stdout.on('data', capture);
    child.stderr.on('data', capture);
  }
  const exit = once(child, 'exit');
  try {
    const deadline = Date.now() + 10000;
    for (;;) {
      assert.ok(child.exitCode === null && !child.signalCode, 'Host exited before readiness');
      const ready = await fetch(origin + '/api/v1/auth/me', {
        signal: AbortSignal.timeout(500),
      }).catch(() => undefined);
      if (ready) {
        await ready.body?.cancel();
        if (ready.status === 401) break;
      }
      assert.ok(Date.now() < deadline, 'Authentication route did not become ready');
      await delay(50);
    }
    await verify(origin, child);
    if (crashAfterVerify) {
      assert.equal(args[0], 'serve');
      assert.equal(child.kill('SIGKILL'), true);
      injected = true;
    }
  } finally {
    let expired = false;
    const timeout = setTimeout(() => {
      expired = true;
      child.kill('SIGKILL');
    }, 8000);
    try {
      if (!injected && child.exitCode === null && !child.signalCode) {
        if (closeInput) child.stdin.end();
        else child.kill('SIGTERM');
      }
      const [code, signal] = await exit;
      assert.ok(!expired, 'Host failed to stop');
      assert.ok(
        injected
          ? signal === 'SIGKILL'
          : code === 0 || (command === process.execPath && signal === 'SIGTERM'),
        'Unexpected host exit: ' + (signal ?? code),
      );
    } finally {
      clearTimeout(timeout);
    }
  }
}

module.exports = { withHost };
