import { engineInventory } from '../modules/service-logs/engine-runtime';
import { Readable } from 'node:stream';
import { EngineError } from '../infrastructure/docker/engine';
import 'reflect-metadata';
import assert from 'node:assert/strict';
import { randomBytes, randomUUID } from 'node:crypto';
import { test } from 'node:test';
import { Test } from '@nestjs/testing';
import type { NestExpressApplication } from '@nestjs/platform-express';
import request from 'supertest';
import type { SshOptions, SshTarget } from '../infrastructure/ssh/ssh.service';
import {
  matchesRuntimeSelector,
  parseRuntimeInventory,
  serviceActionCommand,
  serviceLogsCommand,
} from '../modules/service-logs/host-runtime-inventory';

const containerId = 'a'.repeat(64);
const unit = 'billing.api.service';
const units = [
  unit + ' loaded active running Billing',
  'retry.service loaded activating auto-restart Retrying',
  'missing.service not-found inactive dead Missing',
  'VEYOPS_UNIT_FILES',
  unit + ' enabled enabled',
  'backup.service disabled disabled',
  'backup@.service disabled disabled',
  'alias.service alias -',
].join('\n');

test('inventory preserves container identity and distinguishes active services from unloaded unit files', async () => {
  const [docker] = await engineInventory({
    json: async () => [
      {
        Id: containerId,
        Names: ['/billing-1'],
        Image: 'billing:v1',
        State: 'running',
        Status: 'Up (unhealthy)',
        Labels: {
          'io.veyops.service': 'billing.api',
          'com.docker.compose.project': 'billing',
          'com.docker.compose.service': 'api',
        },
      },
    ],
  } as never);
  assert.equal(docker!.status, 'FAILED');
  assert.equal(docker!.active, true);
  assert.ok(matchesRuntimeSelector(docker!, { kind: 'RUNTIME_NAME' }, 'billing.api'));
  assert.ok(!matchesRuntimeSelector(docker!, { kind: 'RUNTIME_NAME' }, 'billing-1'));
  assert.ok(
    matchesRuntimeSelector(
      docker!,
      { kind: 'COMPOSE_SERVICE', project: 'billing', service: 'api' },
      null,
    ),
  );
  assert.deepEqual(
    parseRuntimeInventory(units).map((i) => [i.name, i.status, i.active]),
    [
      ['backup.service', 'STOPPED', false],
      [unit, 'RUNNING', true],
      ['retry.service', 'RESTARTING', true],
    ],
  );
  assert.throws(() => serviceActionCommand('SYSTEMD', 'backup@.service', 'START'));
  assert.throws(() => serviceActionCommand('SYSTEMD', '--invalid.service', 'START'));
  assert.throws(() => serviceLogsCommand('SYSTEMD', 'billing-1', 20));
});

test('runtime HTTP endpoints link instances, bound and redact logs, and restrict and audit host actions', async () => {
  Object.assign(process.env, {
    DATABASE_CLIENT: 'sqlite',
    DATABASE_PATH: ':memory:',
    WORKER_ENABLED: 'false',
    ENCRYPTION_KEY: randomBytes(32).toString('hex'),
    COOKIE_SECURE: 'false',
    ADMIN_PASSWORD: 'runtime-fixture-password',
  });
  const { AppModule } = await import('../app.module.js');
  const { DatabaseService } = await import('../core/database/database.service.js');
  const { configureApp } = await import('../bootstrap.js');
  const { SshService } = await import('../infrastructure/ssh/ssh.service.js');
  const { CredentialsService } = await import('../modules/credentials/credentials.service.js');
  const host = randomUUID(),
    project = randomUUID(),
    service = randomUUID();
  let dockerAvailable = true,
    denyJournal = false;
  const commands: string[] = [];
  let daemon = 'engine-A',
    switchAfterInspect = false;
  let restartGate: Promise<void> | undefined;
  let dispatched: (() => void) | undefined;
  const labels = {
    'com.docker.compose.project': 'billing',
    'com.docker.compose.service': 'api',
    'io.veyops.service': 'billing.api',
  };
  let standalone: { name: string; state: string; removed: boolean } | undefined;
  const fakeSsh = {
    async withDocker(
      target: SshTarget,
      _opts: unknown,
      run: (engine: unknown) => Promise<unknown>,
    ) {
      assert.equal(target.id, host);
      return run({
        json: async (path: string) => {
          commands.push(path);
          if (path === '/info') return { ID: daemon };
          if (path === '/containers/json?all=1') {
            if (!dockerAvailable) throw Error('offline');
            if (standalone?.removed) return [];

            return [
              {
                Id: containerId,
                Names: ['/' + (standalone?.name ?? 'billing-1')],
                State: standalone?.state ?? 'running',
                Status: 'Up 2 days (unhealthy)',
                Image: 'billing:v1',
                Labels: labels,
              },
            ];
          }
          if (path !== '/containers/' + containerId + '/json') throw new EngineError(404);
          if (standalone?.removed) throw new EngineError(404);
          if (switchAfterInspect) {
            daemon = 'engine-B';
            switchAfterInspect = false;
          }
          return {
            Id: containerId,
            Name: '/' + (standalone?.name ?? 'billing-1'),
            Config: { Tty: true, Labels: standalone ? {} : labels },
            State: { Status: standalone?.state ?? 'running' },
          };
        },
        stream: async (path: string, method: string) => {
          commands.push(path);
          if (path.includes('/logs?')) {
            assert.ok(path.includes('tail=50'));
            return Readable.from([
              Buffer.from('2026-12-01T00:00:00Z Cookie: session=test-cookie\nbare-sensitive\n'),
            ]);
          }
          if (standalone && path.startsWith('/containers/' + containerId + '/rename?')) {
            assert.equal(method, 'POST');
            standalone.name = new URL(path, 'http://fixture').searchParams.get('name')!;
            return Readable.from([]);
          }
          if (standalone && path === '/containers/' + containerId + '?force=0&v=0') {
            assert.equal(method, 'DELETE');
            assert.equal(standalone.state, 'exited');
            standalone.removed = true;
            return Readable.from([]);
          }
          assert.equal(path, '/containers/' + containerId + '/restart');
          assert.equal(method, 'POST');
          if (restartGate) {
            dispatched?.();
            await restartGate;
            throw Error('transport closed');
          }
          return Readable.from([]);
        },
      });
    },
    async execute(target: SshTarget, script: string, options: SshOptions) {
      assert.equal(target.id, host);
      const command = script.replaceAll("'\"'\"'", "'");
      commands.push(command);
      if (command.includes('systemctl show --property=Id,') && !command.includes('journalctl'))
        return { exitCode: 0, stdout: 'Id=' + unit + '\nLoadState=loaded\nActiveState=inactive' };
      if (command.includes('systemctl list-units')) return { exitCode: 0, stdout: units };
      if (command.includes('journalctl')) {
        if (denyJournal)
          options.onData?.(
            'No journal files were opened due to insufficient permissions.',
            'stderr',
          );
        return { exitCode: 0, stdout: '' };
      }
      if (command.includes('systemctl --no-ask-password stop'))
        return { exitCode: 1, stdout: 'sensitive error' };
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
    await app.init();
    const db = app.get(DatabaseService).db,
      credentials = app.get(CredentialsService);
    const base = '/api/v1/servers/' + host + '/runtime-services';
    const viewer = request.agent(app.getHttpServer()),
      operator = request.agent(app.getHttpServer());
    await viewer.get(base).expect(401);
    const owner = await db
      .selectFrom('users')
      .select(['id', 'password_hash'])
      .where('username', '=', 'root')
      .executeTakeFirstOrThrow();
    const time = { created_at: Date.now(), updated_at: Date.now() };
    for (const role of ['VIEWER', 'OPERATOR'] as const) {
      await db
        .insertInto('users')
        .values({
          id: randomUUID(),
          username: role,
          role,
          password_hash: owner.password_hash,
          ...time,
        })
        .execute();
      await (role === 'VIEWER' ? viewer : operator)
        .post('/api/v1/auth/login')
        .send({ username: role, password: process.env.ADMIN_PASSWORD })
        .expect(201);
    }
    await db
      .insertInto('servers')
      .values({ id: host, name: 'fixture', host: '192.0.2.1', username: 'test', ...time })
      .execute();
    await db
      .insertInto('projects')
      .values({ id: project, name: 'Billing', slug: 'billing', created_by: owner.id, ...time })
      .execute();
    await db
      .insertInto('services')
      .values({
        id: service,
        name: 'API',
        slug: 'api',
        runtime_name: 'billing.api',
        project_id: project,
        ...time,
      })
      .execute();
    await db.transaction().execute(async (tx) => {
      const credential = await credentials.storeVariableValue(
        tx,
        owner.id,
        'ACCESS',
        'bare-sensitive',
      );
      await tx
        .insertInto('project_variables')
        .values({
          id: randomUUID(),
          project_id: project,
          key: 'ACCESS',
          credential_id: credential,
          is_secret: 1,
        })
        .execute();
    });
    const inventory = await viewer.get(base).query({ type: 'DOCKER' }).expect(200);
    const [item] = inventory.body.data.items;
    assert.equal(item.id, containerId);
    assert.deepEqual(item.associations, [
      {
        projectId: project,
        projectName: 'Billing',
        serviceId: service,
        serviceName: 'API',
        monitorId: null,
        monitorName: null,
        locationId: null,
        monitorEnabled: false,
      },
    ]);
    assert.equal(commands.length, 1);
    await operator
      .patch('/api/v1/service-monitors/' + service)
      .send({
        expectedRevision: 0,
        locations: [
          {
            serverId: host,
            type: 'DOCKER',
            selector: { kind: 'COMPOSE_SERVICE', project: 'billing', service: 'api' },
            logsEnabled: false,
            monitorEnabled: true,
            alertsEnabled: false,
          },
        ],
      })
      .expect(200);
    const configured = (await viewer.get(base).query({ type: 'DOCKER' }).expect(200)).body.data
      .items[0].associations;
    assert.equal(configured.length, 1);
    assert.equal(configured[0].monitorId, service);
    assert.equal(configured[0].monitorEnabled, true);
    assert.ok(configured[0].locationId);

    const inventoryReads = commands.filter((c) => c.includes('/containers/json?')).length;
    const docker = { id: containerId, type: 'DOCKER' },
      systemd = { id: unit, type: 'SYSTEMD' };
    const calls = commands.length;
    await viewer
      .post(base + '/actions')
      .send({ ...docker, action: 'START' })
      .expect(403);
    await operator
      .post(base + '/actions')
      .send({ ...docker, action: 'DELETE' })
      .expect(400);
    await viewer
      .get(base + '/logs')
      .query({ ...docker, limit: 201 })
      .expect(400);
    assert.equal(commands.length, calls);
    const viewers = [viewer];
    for (let n = 1; n < 10; n++) {
      const username = 'log-viewer-' + n;
      await db
        .insertInto('users')
        .values({
          id: randomUUID(),
          username,
          role: 'VIEWER',
          password_hash: owner.password_hash,
          ...time,
        })
        .execute();
      const session = request.agent(app.getHttpServer());
      await session
        .post('/api/v1/auth/login')
        .send({ username, password: process.env.ADMIN_PASSWORD })
        .expect(201);
      viewers.push(session);
    }
    const responses = await Promise.all(
      viewers.map((session) =>
        session
          .get(base + '/logs')
          .query(docker)
          .expect(200),
      ),
    );
    const logs = responses[0]!;
    for (const response of responses) {
      assert.deepEqual(response.body.data, logs.body.data);
      assert.deepEqual(response.body.data.lines, [
        '2026-12-01T00:00:00Z Cookie: [REDACTED]',
        '[REDACTED]',
      ]);
    }
    const unchanged = await viewer
      .get(base + '/logs')
      .query({ ...docker, cursor: logs.body.data.cursor })
      .expect(200);
    assert.deepEqual(unchanged.body.data.lines, []);
    assert.equal(unchanged.body.data.unchanged, true);
    assert.equal(unchanged.body.data.observedAt, logs.body.data.observedAt);
    assert.equal(commands.filter((c) => c.includes('/containers/json?')).length, inventoryReads);
    assert.equal(commands.filter((c) => c.includes('/logs?')).length, 1);
    await operator
      .post(base + '/actions')
      .send({ ...docker, id: 'f'.repeat(64), action: 'RESTART', requestId: randomUUID() })
      .expect(404);
    const requestId = randomUUID();
    const restart = () =>
      operator
        .post(base + '/actions')
        .send({ ...docker, action: 'RESTART', requestId })
        .expect(201);
    const repeated = await Promise.all([restart(), restart()]);
    assert.deepEqual(
      repeated.map((r) => r.body.data.id),
      [requestId, requestId],
    );
    assert.equal((await restart()).body.data.status, 'SUCCEEDED');
    assert.equal(
      (await viewer.get(base + '/actions/' + requestId).expect(200)).body.data.observed,
      'FAILED',
    );
    await operator
      .post(base + '/actions')
      .send({ ...docker, action: 'STOP', requestId })
      .expect(409);
    assert.equal(commands.filter((c) => c.endsWith('/restart')).length, 1);
    const failed = await operator
      .post(base + '/actions')
      .send({ ...systemd, action: 'STOP', requestId: randomUUID() })
      .expect(201);
    assert.ok(['UNCERTAIN', 'FAILED'].includes(failed.body.data.status));
    assert.doesNotMatch(failed.text, /sensitive error/);
    const audit = await db
      .selectFrom('audit_logs')
      .select(['action', 'details_json'])
      .where('resource_id', '=', host)
      .execute();
    assert.equal(audit.filter((r) => r.action === 'runtime_service.request').length, 2);
    assert.equal(
      JSON.parse(audit.find((r) => r.action === 'runtime_service.restart')!.details_json).success,
      true,
    );
    assert.equal(
      JSON.parse(audit.find((r) => r.action === 'runtime_service.stop')!.details_json).success,
      false,
    );
    let finish!: () => void;
    const sent = new Promise<void>((resolve) => {
      dispatched = resolve;
    });
    restartGate = new Promise<void>((resolve) => {
      finish = resolve;
    });
    const lostKey = randomUUID();
    const lost = { ...docker, action: 'RESTART', requestId: lostKey };
    const original = operator
      .post(base + '/actions')
      .send(lost)
      .expect(201)
      .then((r) => r.body.data);
    await sent;
    try {
      assert.equal(
        (
          await operator
            .post(base + '/actions')
            .send(lost)
            .expect(201)
        ).body.data.status,
        'PROCESSING',
      );
      await operator
        .post(base + '/actions')
        .send({ ...docker, action: 'STOP', requestId: randomUUID() })
        .expect(409);
    } finally {
      finish();
    }
    assert.equal((await original).status, 'UNCERTAIN');
    assert.equal(
      (
        await operator
          .post(base + '/actions')
          .send(lost)
          .expect(201)
      ).body.data.status,
      'UNCERTAIN',
    );
    switchAfterInspect = true;
    const blocked = (
      await operator
        .post(base + '/actions')
        .send({ ...docker, action: 'RESTART', requestId: randomUUID() })
        .expect(201)
    ).body.data;
    assert.equal(blocked.status, 'FAILED');
    daemon = 'replacement-on-same-socket';
    const observation = (await operator.post(base + '/actions/' + lostKey + '/check').expect(201))
      .body.data;
    assert.equal(observation.observed, 'UNAVAILABLE');
    assert.equal(observation.status, 'UNCERTAIN');
    daemon = 'engine-A';
    assert.equal(commands.filter((c) => c.endsWith('/restart')).length, 2);
    await operator
      .post(base + '/actions')
      .send({ ...docker, action: 'RENAME', newName: 'renamed', requestId: randomUUID() })
      .expect(409);
    await operator
      .post(base + '/actions')
      .send({ ...docker, action: 'REMOVE', requestId: randomUUID() })
      .expect(409);
    await viewer
      .post(base + '/actions')
      .send({ ...docker, action: 'REMOVE', requestId: randomUUID() })
      .expect(403);
    await viewer.get(base + '/container-config?ids=invalid').expect(400);
    const missing = (await viewer.get(base + '/container-config?ids=' + 'b'.repeat(64)).expect(200))
      .body.data;
    assert.equal(missing.errors.length, 1);
    assert.deepEqual(missing.configs, []);
    standalone = { name: 'independent', state: 'running', removed: false };
    const remove = { ...docker, action: 'REMOVE', requestId: randomUUID() };
    assert.equal(
      (
        await operator
          .post(base + '/actions')
          .send(remove)
          .expect(201)
      ).body.data.status,
      'FAILED',
    );
    const rename = { ...docker, action: 'RENAME', newName: 'renamed', requestId: randomUUID() };
    for (let attempt = 0; attempt < 2; attempt++) {
      assert.equal(
        (
          await operator
            .post(base + '/actions')
            .send(rename)
            .expect(201)
        ).body.data.status,
        'SUCCEEDED',
      );
    }
    assert.equal(commands.filter((c) => c.includes('/rename?')).length, 1);
    assert.equal(standalone.name, 'renamed');
    standalone.state = 'exited';
    const stoppedRemove = { ...remove, requestId: randomUUID() };
    for (let attempt = 0; attempt < 2; attempt++) {
      const receipt = (
        await operator
          .post(base + '/actions')
          .send(stoppedRemove)
          .expect(201)
      ).body.data;
      assert.equal(receipt.status, 'SUCCEEDED');
      assert.equal(receipt.observed, 'MISSING');
    }
    assert.equal(commands.filter((c) => c.endsWith('?force=0&v=0')).length, 1);
    denyJournal = true;
    await viewer
      .get(base + '/logs')
      .query(systemd)
      .expect(502);
    dockerAvailable = false;
    const partial = (await viewer.get(base).expect(200)).body.data;
    assert.equal(partial.items.length, 3);
    assert.equal(partial.errors.length, 1);
    assert.equal(partial.errors[0].type, 'DOCKER');
    assert.ok(partial.observedAt);
  } finally {
    await app.close();
  }
});
