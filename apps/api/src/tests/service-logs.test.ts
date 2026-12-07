import 'reflect-metadata';
import assert from 'node:assert/strict';
import { randomBytes, randomUUID } from 'node:crypto';
import { test } from 'node:test';
import { Test } from '@nestjs/testing';
import type { NestExpressApplication } from '@nestjs/platform-express';
import request from 'supertest';
import { postgresTestUrl, withIsolatedPostgres } from './helpers/isolated-postgres';
import type { SshOptions, SshTarget } from '../infrastructure/ssh/ssh.service';
import {
  syncServiceLogSources,
  type ServiceLogConfig,
} from '../modules/service-logs/service-log-config';

async function withLogStream(
  url: string,
  cookie: string,
  check: (next: () => Promise<unknown>) => Promise<void>,
) {
  const controller = new AbortController();
  try {
    const response = await fetch(url, {
      headers: { cookie },
      signal: AbortSignal.any([controller.signal, AbortSignal.timeout(10_000)]),
    });
    assert.equal(response.status, 200);
    assert.match(response.headers.get('content-type') ?? '', /text\/event-stream/);
    const reader = response.body!.getReader(),
      decoder = new TextDecoder();
    let buffer = '';
    await check(async () => {
      for (;;) {
        const boundary = buffer.indexOf('\n\n');
        if (boundary < 0) {
          const { done, value } = await reader.read();
          assert.ok(!done, 'service log stream ended before a snapshot');
          buffer += decoder.decode(value, { stream: true });
          continue;
        }
        const frame = buffer.slice(0, boundary);
        buffer = buffer.slice(boundary + 2);
        const data = /^data: (.+)$/m.exec(frame);
        if (data && !/^event: /m.test(frame)) return JSON.parse(data[1]!);
      }
    });
  } finally {
    controller.abort();
  }
}

async function checkServiceLogs(url?: string) {
  Object.assign(process.env, {
    DATABASE_CLIENT: url ? 'postgres' : 'sqlite',
    DATABASE_PATH: ':memory:',
    ENCRYPTION_KEY: randomBytes(32).toString('hex'),
    ADMIN_PASSWORD: 'logs-admin-fixture',
    COOKIE_SECURE: 'false',
    WORKER_ENABLED: 'false',
  });
  if (url) process.env.DATABASE_URL = url;
  const { AppModule } = await import('../app.module.js');
  const { DatabaseService } = await import('../core/database/database.service.js');
  const { configureApp } = await import('../bootstrap.js');
  const { SshService } = await import('../infrastructure/ssh/ssh.service.js');
  const { CredentialsService } = await import('../modules/credentials/credentials.service.js');
  const { ServiceLogsService } = await import('../modules/service-logs/service-logs.service.js');
  const { ServersService } = await import('../modules/servers/servers.service.js');
  const { AuditService } = await import('../modules/audit/audit.service.js');
  const project = randomUUID(),
    service = randomUUID(),
    host = randomUUID(),
    missingHost = randomUUID();
  const runtimeName = 'log-fixture.backend',
    container = 'a'.repeat(64),
    forbiddenContainer = 'b'.repeat(64);
  const stamp = new Date().toISOString().replace('Z', '123456Z');
  let online = true,
    vacuumed = false,
    journalDenied = false,
    recreated = false,
    dockerReads = 0,
    hold = false,
    release = () => {},
    started = () => {};
  const calls: string[] = [];
  const fakeSsh = {
    execute: async (target: SshTarget, wrapped: string, options: SshOptions) => {
      const command = wrapped.replaceAll("'\"'\"'", "'");
      calls.push(command);
      if (!online || target.id === missingHost)
        return { exitCode: 1, stdout: 'SSH password=should-not-be-stored' };
      if (command.includes('docker ps'))
        return {
          exitCode: 0,
          stdout:
            [
              [recreated ? 'c'.repeat(64) : container, 'app-replica-1', runtimeName],
              [recreated ? 'c'.repeat(64) : container, 'app-replica-1', runtimeName],
              [forbiddenContainer, runtimeName, 'some.other'],
              [forbiddenContainer, 'another-container', ''],
            ]
              .map((r) => r.join('\t'))
              .join('\n') + '\n',
        };
      if (command.includes('docker logs')) {
        assert.ok(command.includes(recreated ? 'c'.repeat(64) : container));
        assert.ok(!command.includes(forbiddenContainer));
        dockerReads++;
        if (hold) {
          started();
          await new Promise<void>((r) => {
            release = r;
          });
          return { exitCode: 0, stdout: new Date().toISOString() + ' after-disable\n' };
        }
        const skip = Number(/-v skip=(\d+)/.exec(command)?.[1]);
        if (recreated) return { exitCode: 0, stdout: skip ? '' : stamp + ' new container\n' };
        const lines = Array.from(
          { length: 152 },
          (_, i) =>
            stamp +
            ' ' +
            (i < 2
              ? 'repeated line'
              : 'ENTRY ' +
                i +
                ' bare-sensitive password=demo-secret {"api_key":"json-secret"} Authorization: Bearer header-secret'),
        );
        return {
          exitCode: 0,
          stdout: lines
            .slice(skip, skip + 151)
            .map((s) => s + '\n')
            .join(''),
        };
      }
      if (command.includes('systemctl show')) return { exitCode: 0, stdout: 'loaded\n' };
      if (command.includes('journalctl')) {
        assert.ok(command.includes("'log-fixture.backend.service'"));
        if (journalDenied) {
          options.onData?.(
            'No journal files were opened due to insufficient permissions.',
            'stderr',
          );
          return { exitCode: 0, stdout: '' };
        }
        if (vacuumed && command.includes("--after-cursor='s=fixture;i=1'")) {
          options.onData?.('Failed to seek to cursor: Cannot assign requested address', 'stderr');
          return { exitCode: 1, stdout: '' };
        }
        const journal = JSON.stringify({
          __REALTIME_TIMESTAMP: String(Date.now() * 1000),
          __CURSOR: 's=fixture;i=1',
          MESSAGE: 'journal bare-sensitive',
        });
        return {
          exitCode: 0,
          stdout: command.includes('--after-cursor')
            ? ''
            : journal +
              '\n' +
              (vacuumed ? journal.replace('s=fixture;i=1', 's=fixture;i=2') + '\n' : ''),
        };
      }
      throw new Error('unexpected command');
    },
  };
  const module = await Test.createTestingModule({ imports: [AppModule] })
    .overrideProvider(SshService)
    .useValue(fakeSsh)
    .compile();
  const app = module.createNestApplication<NestExpressApplication>({ logger: false });
  configureApp(app);
  try {
    await app.listen(0, '127.0.0.1');
    const db = app.get(DatabaseService).db,
      decrypt = app.get(CredentialsService),
      sampler = app.get(ServiceLogsService);
    const api = request.agent(app.getHttpServer());
    const base = '/api/v1/projects/' + project + '/services/' + service + '/logs';
    await api.get(base + '/entries').expect(401);
    await api.get(base + '/stream').expect(401);
    await api
      .post('/api/v1/auth/login')
      .send({ username: 'root', password: 'logs-admin-fixture' })
      .expect(201);
    const owner = await db
      .selectFrom('users')
      .select(['id', 'password_hash'])
      .where('username', '=', 'root')
      .executeTakeFirstOrThrow();
    const time = { created_at: Date.now(), updated_at: Date.now() };
    await db
      .insertInto('users')
      .values({
        id: randomUUID(),
        username: 'log-viewer',
        role: 'VIEWER',
        password_hash: owner.password_hash,
        ...time,
      })
      .execute();
    const viewer = request.agent(app.getHttpServer());
    const login = await viewer
      .post('/api/v1/auth/login')
      .send({ username: 'log-viewer', password: 'logs-admin-fixture' })
      .expect(201);
    const cookie = login.get('set-cookie')![0]!.split(';')[0]!;
    const stream = (await app.getUrl()) + base + '/stream';
    await viewer
      .post(base + '/refresh')
      .send({})
      .expect(403);
    await db
      .insertInto('projects')
      .values({
        id: project,
        name: 'service log fixture',
        slug: 'log-fixture',
        created_by: owner.id,
        ...time,
      })
      .execute();
    await db
      .insertInto('services')
      .values({
        id: service,
        project_id: project,
        name: 'backend',
        slug: 'backend',
        runtime_name: runtimeName,
        ...time,
      })
      .execute();
    await db
      .insertInto('servers')
      .values(
        [host, missingHost].map((id, i) => ({
          id,
          name: 'fixture-' + i,
          username: 'test',
          host: '192.0.2.' + (i + 1),
          ...time,
        })),
      )
      .execute();
    await db.transaction().execute(async (tx) => {
      const credential = await decrypt.storeVariableValue(
        tx,
        owner.id,
        'TEST_SECRET',
        'bare-sensitive',
      );
      await tx
        .insertInto('project_variables')
        .values({
          id: randomUUID(),
          project_id: project,
          key: 'TEST_SECRET',
          credential_id: credential,
          is_secret: 1,
        })
        .execute();
    });
    const config = (mode: ServiceLogConfig['mode'], enabled = true) =>
      db.transaction().execute((tx) =>
        syncServiceLogSources(tx, project, service, {
          mode,
          enabled,
          serverIds: [host, missingHost],
        }),
      );
    await sampler.tick();
    assert.equal(calls.length, 0);
    await config('DOCKER');
    const refresh = async (ids?: string[]) =>
      (
        await api
          .post(base + '/refresh')
          .send(ids ? { sourceIds: ids } : {})
          .expect(201)
      ).body.data.items as {
        id: string;
        serverId: string;
        status: string;
        enabled: boolean;
        error: string | null;
        lastSuccessAt: number | null;
      }[];
    const status = await refresh();
    const a = status.find((s) => s.serverId === host)!;
    assert.equal(a.status, 'OK');
    assert.ok(a.lastSuccessAt);
    assert.equal(status.find((s) => s.serverId === missingHost)?.status, 'ERROR');
    assert.ok(!JSON.stringify(status).includes('should-not-be-stored'));
    assert.equal(dockerReads, 1);
    await refresh([a.id]);
    await refresh([a.id]);
    const entries = async (query: Record<string, unknown> = {}) =>
      (
        await viewer
          .get(base + '/entries')
          .query(query)
          .expect(200)
      ).body.data as {
        items: { id: string; instance: string; at: number; message: string; serverId: string }[];
        nextCursor: string | null;
      };
    const page = await entries({ limit: 100, sourceId: a.id });
    const readsBeforeStream = calls.length;
    await viewer
      .get(base + '/stream')
      .query({ before: 'old-cursor' })
      .expect(400);
    await viewer.get(base.replace(project, randomUUID()) + '/stream').expect(404);
    await withLogStream(stream + '?instance=' + container, cookie, async (next) => {
      assert.deepEqual(await next(), await entries({ instance: container, limit: 50 }));
    });
    assert.equal(calls.length, readsBeforeStream);
    assert.equal(page.items.length, 100);
    assert.ok(page.nextCursor);
    const tail = await entries({ before: page.nextCursor!, limit: 100 });
    assert.equal(tail.items.length, 52);
    const all = [...page.items, ...tail.items];
    assert.equal(new Set(all.map((l) => l.id)).size, 152);
    assert.equal(all.filter((l) => l.message === 'repeated line').length, 2);
    assert.ok(
      all.every(
        (l) =>
          l.instance === container &&
          l.serverId === host &&
          !l.message.includes('bare-sensitive') &&
          !l.message.includes('json-secret') &&
          !l.message.includes('header-secret') &&
          !l.message.includes('demo-secret'),
      ),
    );
    assert.ok(all.some((l) => l.message.includes('[REDACTED]')));
    assert.ok(all[0]!.message.startsWith('ENTRY 151'));
    online = false;
    const error = (await refresh([a.id])).find((s) => s.id === a.id)!;
    assert.equal(error.status, 'ERROR');
    assert.equal((await entries({ serverId: host, limit: 200 })).items.length, 152);
    online = true;
    const filteredStream = stream + '?serverId=' + host + '&sourceId=' + a.id + '&limit=200';
    const filteredPage = () => entries({ serverId: host, sourceId: a.id, limit: 200 });
    await withLogStream(filteredStream, cookie, async (next) => {
      assert.deepEqual(await next(), await filteredPage());
      recreated = true;
      await refresh([a.id]);
      assert.deepEqual(await next(), await filteredPage());
    });
    await withLogStream(filteredStream, cookie, async (next) => {
      assert.deepEqual(await next(), await filteredPage());
    });
    assert.equal((await entries({ instance: 'c'.repeat(64) })).items[0]?.message, 'new container');
    assert.equal((await entries({ instance: container, limit: 200 })).items.length, 152);
    recreated = false;
    await config('SYSTEMD');
    const journal = (await refresh()).find((s) => s.enabled && s.serverId === host)!;
    assert.equal(journal.status, 'OK');
    await refresh([journal.id]);
    const journalPage = await entries({ sourceId: journal.id, instance: runtimeName + '.service' });
    assert.equal(journalPage.items.length, 1);
    assert.equal(journalPage.items[0]!.message, 'journal [REDACTED]');
    journalDenied = true;
    assert.equal((await refresh([journal.id])).find((s) => s.id === journal.id)!.status, 'ERROR');
    journalDenied = false;
    vacuumed = true;
    assert.match((await refresh([journal.id])).find((s) => s.id === journal.id)!.error!, /轮转/);
    assert.equal((await refresh([journal.id])).find((s) => s.id === journal.id)!.status, 'OK');
    assert.equal((await entries({ sourceId: journal.id })).items.length, 2);
    assert.equal((await entries({ sourceId: a.id, limit: 200 })).items.length, 153);
    await api
      .post(base + '/refresh')
      .send({ sourceIds: [a.id] })
      .expect(400);
    await api
      .get(base + '/entries')
      .query({ before: 'invalid' })
      .expect(400);
    await api.get(base.replace(project, randomUUID()) + '/entries').expect(404);
    await config('DOCKER');
    const competitor = new ServiceLogsService(
      app.get(DatabaseService),
      app.get(SshService),
      app.get(ServersService),
      decrypt,
      app.get(AuditService),
    );
    const unreachable = status.find((s) => s.serverId === missingHost)!.id;
    for (let start = 0; start < 5002; start += 100) {
      const rows = Array.from({ length: Math.min(100, 5002 - start) }, (_, i) => ({
        id: (i + start).toString(16).padStart(64, '0'),
        source_id: unreachable,
        instance_id: 'fixture',
        instance_name: 'fixture',
        at: Date.now() - 1000,
        stream: 'combined' as const,
        message: 'bounded retention',
      }));
      await db.insertInto('service_log_entries').values(rows).execute();
    }
    await refresh([unreachable]);
    const size = await db
      .selectFrom('service_log_entries')
      .select((eb) => eb.fn.countAll<number>().as('n'))
      .where('source_id', '=', unreachable)
      .executeTakeFirstOrThrow();
    assert.equal(Number(size.n), 5000);
    hold = true;
    const entered = new Promise<void>((r) => {
      started = r;
    });
    const fetching = refresh([a.id]);
    await entered;
    const previousReads = dockerReads;
    await competitor.refresh(project, service, [a.id], owner.id);
    assert.equal(dockerReads, previousReads, 'other worker must respect the source lease');
    await config('DOCKER', false);
    release();
    await fetching;
    hold = false;
    assert.equal((await entries({ sourceId: a.id, limit: 200 })).items.length, 153);
    const old = all[0]!;
    await db
      .updateTable('service_log_entries')
      .set({ at: Date.now() - 8 * 86400000 })
      .where('id', '=', old.id)
      .execute();
    assert.equal((await entries({ sourceId: a.id, limit: 200 })).items.length, 152);
    const hidden = await refresh();
    assert.ok(hidden.every((s) => !s.enabled));
    await competitor.tick();
    assert.equal(
      await db
        .selectFrom('service_log_entries')
        .select('id')
        .where('id', '=', old.id)
        .executeTakeFirst(),
      undefined,
    );
    await competitor.onModuleDestroy();
    await db
      .updateTable('services')
      .set({ archived_at: Date.now() })
      .where('id', '=', service)
      .execute();
    await api.get(base + '/sources').expect(404);
    assert.ok(
      !calls.some((command) =>
        /docker (?:run|restart|stop)|systemctl (?:start|restart)/.test(command),
      ),
    );
  } finally {
    await app.close();
  }
}
test('SQLite service logs collect matching instances incrementally, redact, paginate and honor opt-out', () =>
  checkServiceLogs());
test(
  'PostgreSQL service logs collect matching instances incrementally, redact, paginate and honor opt-out',
  { skip: !postgresTestUrl },
  () => withIsolatedPostgres(postgresTestUrl!, checkServiceLogs),
);
