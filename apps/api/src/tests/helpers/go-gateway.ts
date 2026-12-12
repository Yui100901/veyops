import { spawn } from 'node:child_process';
import { once } from 'node:events';
import { createServer } from 'node:net';
import { join } from 'node:path';
import { setTimeout } from 'node:timers/promises';

export async function startGoGateway(
  binary: string,
  upstream: string,
  workspace: string,
  modules = 'auth,credentials,git-catalog',
) {
  const socket = createServer().listen(0, '127.0.0.1');
  await once(socket, 'listening');
  const address = socket.address();
  if (!address || typeof address === 'string') throw new Error('expected TCP port');
  const port = address.port;
  await new Promise<void>((ok, fail) => socket.close((error) => (error ? fail(error) : ok())));
  const origin = 'http://127.0.0.1:' + port;
  const child = spawn(binary, ['serve'], {
    cwd: workspace,
    stdio: 'inherit',
    env: {
      ...process.env,
      PORT: String(port),
      HOST: '127.0.0.1',
      TS_UPSTREAM: upstream,
      WEB_DIST: join(workspace, 'apps/web/dist'),
      GO_CONTROL_MODULES: modules,
    },
  });
  const exit = once(child, 'exit');
  const close = async () => {
    if (child.exitCode === null && child.signalCode === null) child.kill();
    await exit;
  };
  try {
    for (let i = 0; i < 100; i++) {
      if (child.exitCode !== null || child.signalCode !== null)
        throw new Error('Go gateway exited');
      if (
        await fetch(origin + '/api/v1/health').then(
          (r) => r.ok,
          () => false,
        )
      )
        return { origin, close };
      await setTimeout(60);
    }
    throw new Error('Go gateway did not become ready');
  } catch (error) {
    await close();
    throw error;
  }
}
