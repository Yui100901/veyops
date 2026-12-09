import 'reflect-metadata';
import assert from 'node:assert/strict';
import { randomBytes, randomUUID } from 'node:crypto';
import { test } from 'node:test';
import { BadRequestException } from '@nestjs/common';
import type { NestExpressApplication } from '@nestjs/platform-express';
import { Test } from '@nestjs/testing';
import {
  prepareTargets,
  type TargetPreviewProgress,
} from '../modules/execution-graphs/target-batch-preview';

test('target preview streams completed checks before the last host finishes and enforces the role on the route', async () => {
  Object.assign(process.env, {
    DATABASE_CLIENT: 'sqlite',
    DATABASE_PATH: ':memory:',
    WORKER_ENABLED: 'false',
    COOKIE_SECURE: 'false',
    ADMIN_PASSWORD: 'preview-stream-test-password',
    ENCRYPTION_KEY: randomBytes(32).toString('hex'),
  });
  const { AppModule } = await import('../app.module.js');
  const { configureApp } = await import('../bootstrap.js');
  const { GraphRunnerService } =
    await import('../modules/execution-graphs/graph-runner.service.js');
  const { DatabaseService } = await import('../core/database/database.service.js');

  const fast = randomUUID();
  const slow = randomUUID();
  let finish!: () => void;
  const gate = new Promise<void>((resolve) => {
    finish = resolve;
  });
  let attempts = 0;
  let fail = false;
  const module = await Test.createTestingModule({ imports: [AppModule] })
    .overrideProvider(GraphRunnerService)
    .useValue({
      async previewTargets(
        _project: string,
        _flow: string,
        _body: unknown,
        progress: (value: TargetPreviewProgress) => void,
        signal: AbortSignal,
      ) {
        attempts++;
        const plans = await prepareTargets(
          [slow, fast],
          async (id) => {
            if (id === slow) await gate;
            if (fail && id === fast) throw new BadRequestException('缺少历史产物');
            return { name: id };
          },
          progress,
          signal,
        );
        return { targets: plans.map(({ serverId }) => ({ serverId })) };
      },
    })
    .compile();
  const app = module.createNestApplication<NestExpressApplication>({ logger: false });
  configureApp(app);
  try {
    await app.listen(0, '127.0.0.1');
    const db = app.get(DatabaseService).db;
    const owner = await db
      .selectFrom('users')
      .select('password_hash')
      .where('username', '=', 'root')
      .executeTakeFirstOrThrow();
    const base = (await app.getUrl()) + '/api/v1';
    async function login(role: 'VIEWER' | 'OPERATOR') {
      await db
        .insertInto('users')
        .values({
          id: randomUUID(),
          username: role,
          role,
          ...owner,
          created_at: Date.now(),
          updated_at: Date.now(),
        })
        .execute();
      const response = await fetch(base + '/auth/login', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ username: role, password: process.env.ADMIN_PASSWORD }),
      });
      assert.equal(response.status, 201);
      const cookie = response.headers.get('set-cookie')?.split(';')[0];
      assert.ok(cookie);
      return cookie;
    }
    const url =
      base + '/projects/' + randomUUID() + '/execution-graph/flows/start/preview-targets/stream';
    const post = (cookie?: string) =>
      fetch(url, {
        method: 'POST',
        body: JSON.stringify({ version: 1 }),
        headers: { 'Content-Type': 'application/json', ...(cookie && { cookie }) },
        signal: AbortSignal.timeout(8000),
      });
    assert.equal((await post()).status, 401);
    assert.equal((await post(await login('VIEWER'))).status, 403);
    assert.equal(attempts, 0);
    const operator = await login('OPERATOR');
    const response = await post(operator);
    assert.equal(response.status, 200);
    assert.match(response.headers.get('content-type') ?? '', /application\/x-ndjson/);
    assert.equal(response.headers.get('x-accel-buffering'), 'no');
    const reader = response.body!.getReader();
    const decoder = new TextDecoder();
    let buffered = '';
    async function frame() {
      while (!buffered.includes('\n')) {
        const { value, done } = await reader.read();
        if (done) return undefined;
        buffered += decoder.decode(value, { stream: true });
      }
      const end = buffered.indexOf('\n');
      const record = JSON.parse(buffered.slice(0, end));
      buffered = buffered.slice(end + 1);
      return record;
    }
    assert.deepEqual(await frame(), { type: 'progress', completed: 0, total: 2 });
    assert.deepEqual(await frame(), { type: 'progress', completed: 1, total: 2, serverId: fast });
    finish();
    assert.deepEqual(await frame(), { type: 'progress', completed: 2, total: 2, serverId: slow });
    assert.deepEqual(await frame(), {
      type: 'result',
      data: { targets: [{ serverId: slow }, { serverId: fast }] },
    });
    assert.equal(await frame(), undefined);

    fail = true;
    const failed = await post(operator);
    const records = (await failed.text())
      .trim()
      .split('\n')
      .map((line) => JSON.parse(line));
    assert.equal(records.at(-1).type, 'error');
    assert.equal(records.at(-1).status, 400);
    assert.deepEqual(records.at(-1).failures, [{ serverId: fast, message: '缺少历史产物' }]);
    assert.ok(!records.some((event) => event.type === 'result'));
  } finally {
    finish();
    await app.close();
  }
});
