import 'reflect-metadata';
import assert from 'node:assert/strict';
import { randomUUID, randomBytes } from 'node:crypto';
import { spawnSync } from 'node:child_process';
import { test } from 'node:test';
import { Test } from '@nestjs/testing';
import type { NestExpressApplication } from '@nestjs/platform-express';
import request from 'supertest';
import { SshService, type SshOptions } from '../infrastructure/ssh/ssh.service';
import { incidentSampler } from '../modules/monitoring/incident-sampler';
import { parseIncident } from '../modules/monitoring/incident-data';
import { postgresTestUrl, withIsolatedPostgres } from './helpers/isolated-postgres';

const fixture = {
  intervalMs: 500,
  cpu: [],
  rss: [],
  ports: [
    { protocol: 'tcp', address: '0.0.0.0', port: 80, owner: null },
    { protocol: 'tcp6', address: '::', port: 80, owner: null },
  ],
  docker: [{ id: 'a'.repeat(64), name: 'service', spec: '9090/tcp', address: null, port: null }],
  notes: ['OWNER_PARTIAL'],
};
test('snapshot field allowlist preserves bind addresses and exposed-only ports', () => {
  assert.deepEqual(parseIncident(JSON.stringify({ ...fixture, cmdline: 'untrusted' })), fixture);
  assert.throws(() =>
    parseIncident(
      JSON.stringify({ ...fixture, ports: [{ ...fixture.ports[0], address: 'not an IP' }] }),
    ),
  );
});
const linuxPython =
  process.platform === 'linux' && spawnSync('python3', ['--version']).status === 0;
test(
  'Linux sampler measures live CPU deltas and rejects reused PIDs',
  { skip: !linuxPython },
  () => {
    const head = incidentSampler.slice(0, incidentSampler.indexOf('page_size=os.sysconf'));
    const checks = `
old={(1,11):('old',120,4),(2,22):('live',30,4)}
new={(1,44):('new',160,5),(2,22):('live',55,6)}
cpu,rss=rank(old,new,0.5,100)
assert [(p['pid'],p['value']) for p in cpu]==[(2,50)]
assert [p['pid'] for p in rss]==[2,1]
from unittest.mock import patch, MagicMock
from io import BytesIO
cid='f'*64
def reply(args,**opts):
    assert '--host' in args and args[args.index('--host')+1].startswith('unix://')
    if 'inspect' in args:
        assert args[-1]==cid
        line=cid+' /app '+json.dumps({'80/tcp':[{'HostIp':'::','HostPort':'8080'}]})+' '+json.dumps({'80/tcp':{},'5000/udp':{}})
    else:line=cid
    response=MagicMock()
    response.__enter__.return_value=response
    response.stdout=BytesIO(line.encode())
    response.wait.return_value=0
    return response
with patch('subprocess.Popen',reply):
    bindings=docker()
    assert {(r['spec'],r['port']) for r in bindings}=={('80/tcp',8080),('5000/udp',None)}

`;
    assert.equal(spawnSync('python3', ['-I', '-S', '-c', head + checks]).status, 0);
    const live = spawnSync('python3', ['-I', '-S', '-c', incidentSampler], {
      encoding: 'utf8',
      timeout: 16000,
    });
    assert.equal(live.status, 0, live.stderr);
    const parsed = parseIncident(live.stdout);
    assert.ok(parsed.intervalMs >= 400);
    assert.ok(parsed.rss.length > 0);
  },
);
async function verify(url?: string) {
  const password = randomBytes(24).toString('hex');
  Object.assign(process.env, {
    DATABASE_CLIENT: url ? 'postgres' : 'sqlite',
    DATABASE_PATH: ':memory:',
    ADMIN_PASSWORD: password,
    COOKIE_SECURE: 'false',
    ENCRYPTION_KEY: randomBytes(32).toString('hex'),
    WORKER_ENABLED: 'false',
  });
  if (url) process.env.DATABASE_URL = url;
  const { AppModule } = await import('../app.module.js');
  const { DatabaseService } = await import('../core/database/database.service.js');
  const { configureApp } = await import('../bootstrap.js');
  let calls = 0,
    offline = false;
  let release!: () => void, started!: () => void;
  const gate = new Promise<void>((r) => (release = r)),
    entered = new Promise<void>((r) => (started = r));
  const m = await Test.createTestingModule({ imports: [AppModule] })
    .overrideProvider(SshService)
    .useValue({
      execute: async (_: unknown, _cmd: string, opts: SshOptions) => {
        calls++;
        started();
        await gate;
        if (offline) throw new Error('private error detail');
        opts.onData!(JSON.stringify(fixture), 'stdout');
        return { exitCode: 0 };
      },
    })
    .compile();
  const app = m.createNestApplication<NestExpressApplication>({ logger: false });
  configureApp(app);
  try {
    await app.init();
    const db = app.get(DatabaseService).db,
      agent = request.agent(app.getHttpServer()),
      viewer = request.agent(app.getHttpServer());
    await agent.post('/api/v1/auth/login').send({ username: 'root', password }).expect(201);
    const owner = await db
      .selectFrom('users')
      .select('password_hash')
      .where('username', '=', 'root')
      .executeTakeFirstOrThrow();
    const at = { created_at: Date.now(), updated_at: Date.now() };
    await db
      .insertInto('users')
      .values({ ...owner, id: randomUUID(), username: 'viewer', role: 'VIEWER', ...at })
      .execute();
    await viewer.post('/api/v1/auth/login').send({ username: 'viewer', password }).expect(201);
    const id = randomUUID(),
      other = randomUUID();
    await db
      .insertInto('servers')
      .values(
        [id, other].map((id) => ({ id, name: 'Linux', host: 'test', username: 'ops', ...at })),
      )
      .execute();
    await db.updateTable('monitor_settings').set({ enabled: 1 }).execute();
    const path = '/api/v1/monitoring/servers/' + id + '/snapshots';
    await viewer.post(path).send({}).expect(403);
    assert.equal((await agent.get(path)).body.data.length, 0);
    const pending = agent
      .post(path)
      .send({})
      .expect(201)
      .then((r) => r.body.data);
    await entered;
    try {
      await agent.post(path).send({}).expect(409);
    } finally {
      release();
    }
    const first = await pending;
    assert.equal(first.status, 'PARTIAL');
    assert.deepEqual((await viewer.get(path + '/' + first.id).expect(200)).body.data.data, fixture);
    await viewer.get(path.replace(id, other) + '/' + first.id).expect(404);
    await viewer.get(path).expect(200);
    assert.equal(calls, 1);
    offline = true;
    const failed = (await agent.post(path).send({}).expect(201)).body.data;
    assert.equal(failed.status, 'FAILED');
    assert.equal(failed.data, null);
    assert.ok(!JSON.stringify(failed).includes('private'));
    assert.deepEqual((await viewer.get(path + '/' + first.id)).body.data.data, fixture);
    for (let i = 0; i < 20; i++) await agent.post(path).send({}).expect(201);
    assert.equal((await viewer.get(path)).body.data.length, 20);
    await viewer.get(path + '/' + first.id).expect(404);
  } finally {
    release();
    await app.close();
  }
}
test('SQLite snapshot isolation, role checks, partial reports and retention', () => verify());
test(
  'PostgreSQL snapshot isolation, role checks, partial reports and retention',
  { skip: !postgresTestUrl },
  () => withIsolatedPostgres(postgresTestUrl!, verify),
);
