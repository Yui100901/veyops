import type { NestExpressApplication } from '@nestjs/platform-express';
import { spawn } from 'node:child_process';
import { once } from 'node:events';
import { createServer, type AddressInfo } from 'node:net';
import { setTimeout } from 'node:timers/promises';
import type { TestContext } from 'node:test';
import request from 'supertest';
import { migrateGatewayFixture } from './go-gateway';

// Run the very same editor and runner contract suite against either owner.
export async function graphAgent(t: TestContext, app: NestExpressApplication) {
  return request.agent(
    await testGateway(t, app, 'execution-graphs', process.env.VEYOPS_TEST_GRAPH_GATEWAY),
  );
}

export async function testGateway(
  t: TestContext,
  app: NestExpressApplication,
  modules: string,
  bin?: string,
) {
  if (!bin) return app.getHttpServer();
  migrateGatewayFixture(bin, modules);
  await app.listen(0, '127.0.0.1');
  const reserve = createServer();
  reserve.listen(0, '127.0.0.1');
  await once(reserve, 'listening');
  const { port } = reserve.address() as AddressInfo;
  await new Promise<void>((resolve) => reserve.close(() => resolve()));
  const origin = 'http://127.0.0.1:' + port;
  const gateway = spawn(bin, ['serve'], {
    env: {
      ...process.env,
      HOST: '127.0.0.1',
      PORT: String(port),
      TS_UPSTREAM: await app.getUrl(),
      GO_CONTROL_MODULES: modules,
    },
    stdio: ['ignore', 'ignore', 'pipe'],
  });
  let diagnostic = '';
  gateway.stderr.on('data', (chunk) => {
    diagnostic = (diagnostic + chunk).slice(-1024);
  });
  const closed = once(gateway, 'exit');
  t.after(async () => {
    gateway.kill();
    await closed;
  });
  for (let i = 0; i < 100; i++) {
    if (gateway.exitCode !== null) throw new Error('Go gateway exited: ' + diagnostic);
    try {
      const response = await fetch(origin + '/api/v1/auth/me');
      if (response.status === 401) return origin;
    } catch {
      /* listener is starting */
    }
    await setTimeout(50);
  }
  throw new Error('Go gateway startup timed out: ' + diagnostic);
}
