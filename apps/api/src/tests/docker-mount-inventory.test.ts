import 'reflect-metadata';
import assert from 'node:assert/strict';
import { randomUUID, randomBytes } from 'node:crypto';
import { spawnSync } from 'node:child_process';
import { test } from 'node:test';
import { Test } from '@nestjs/testing';
import type { NestExpressApplication } from '@nestjs/platform-express';
import request from 'supertest';
import { SshService, type SshOptions } from '../infrastructure/ssh/ssh.service';
import { inventoryScript } from '../modules/service-logs/mount-inventory-collector';
import { parseMountInventory } from '../modules/service-logs/mount-inventory-data';
import { postgresTestUrl, withIsolatedPostgres } from './helpers/isolated-postgres';

const fixture = {
  engine: 'local-engine',
  notes: ['CONTAINER_INSPECT'],
  containers: [
    {
      id: 'a'.repeat(64),
      name: 'stopped-app',
      state: 'exited',
      runtimeLabel: null,
      composeProject: null,
      composeService: null,
      hints: 'shared',
      mounts: null,
    },
  ],
  volumes: [],
};
test(
  'Docker collector retains stopped containers, exact paths and partial inspect evidence',
  { skip: process.platform !== 'linux' || spawnSync('python3', ['--version']).status !== 0 },
  () => {
    const fake = String.raw`
from unittest.mock import patch,MagicMock
from io import BytesIO
import json
def cli(argv,**kw):
    off=argv.index('docker')
    if argv[off+1]=='context':
        args=argv[off+1:]
    else:
        assert argv[off+1]=='--host' and argv[off+2]=='unix:///fixture/docker.sock'
        args=argv[off+3:]
    ids=[c*64 for c in 'abc']
    status=0
    def tsv(row):return '\t'.join(json.dumps(x) for x in row)
    if args[:2]==['context','inspect']:data='unix:///fixture/docker.sock'
    elif args[0]=='info': data='local-engine'
    elif args[0]=='ps':
        assert '-a' in args and '--no-trunc' in args
        data='\n'.join(tsv([cid,'app-'+cid[0],state,'shared','','','']) for cid,state in zip(ids,['running','exited','created']))
    elif args[:2]==['volume','ls']:data='"shared"\n"unattached"'
    elif args[:2]==['volume','inspect']:
        data='\n'.join(tsv([name,'local','local','/vol/'+name]) for name in args[args.index('--')+1:])
    elif args[:2]==['container','inspect']:
        selected=args[args.index('--')+1:]
        if ids[2] in selected:data='';status=1
        else:
            def mounts(cid):
                second=cid==ids[1]
                return [{'Type':'volume','Name':'shared','Source':'/vol/shared','Destination':'/backup' if second else '/data','RW':not second},{'Type':'bind','Source':'/host/data','Destination':'/archive' if second else '/data2','RW':False},{'Type':'bind','Source':'/host/data/child','Destination':'/sub','RW':True},{'Type':'tmpfs','Destination':'/tmp','RW':True}]
            data='\n'.join(tsv([cid,mounts(cid)]) for cid in selected)
    else: raise AssertionError(args)
    proc=MagicMock();proc.__enter__.return_value=proc;proc.stdout=BytesIO(data.encode());proc.wait.return_value=status
    return proc
with patch('subprocess.Popen',cli):
`;
    const command =
      fake +
      inventoryScript
        .split('\n')
        .map((line) => '    ' + line)
        .join('\n');
    const r = spawnSync('python3', ['-I', '-S', '-c', command], {
      env: { ...process.env, DOCKER_CONTEXT: 'fixture' },
      encoding: 'utf8',
      timeout: 10000,
    });
    assert.equal(r.status, 0, r.stderr);
    const parsed = parseMountInventory(r.stdout);
    assert.deepEqual(parsed.notes, ['CONTAINER_INSPECT']);
    assert.deepEqual(
      parsed.containers.map((c) => c.state),
      ['running', 'exited', 'created'],
    );
    assert.deepEqual(
      parsed.containers
        .slice(0, 2)
        .map((c) => c.mounts?.map((m) => [m.type, m.name, m.source, m.target, m.rw])),
      [false, true].map((second) => [
        ['volume', 'shared', '/vol/shared', second ? '/backup' : '/data', !second],
        ['bind', null, '/host/data', second ? '/archive' : '/data2', false],
        ['bind', null, '/host/data/child', '/sub', true],
        ['tmpfs', null, null, '/tmp', true],
      ]),
    );
    assert.equal(parsed.containers[2].mounts, null);
    assert.equal(parsed.containers[2].hints, 'shared');
    assert.deepEqual(
      parsed.volumes.map((v) => v.name),
      ['shared', 'unattached'],
    );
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
    const path = '/api/v1/servers/' + id + '/docker-mount-reports';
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
    assert.equal(
      (await viewer.get(path + '/' + first.id).expect(200)).body.data.report.containers[0].hints,
      'shared',
    );
    await viewer.get(path.replace(id, other) + '/' + first.id).expect(404);
    await viewer.get(path).expect(200);
    assert.equal(calls, 1);
    offline = true;
    const failed = (await agent.post(path).send({}).expect(201)).body.data;
    assert.equal(failed.status, 'FAILED');
    assert.equal(failed.report, null);
    assert.ok(!JSON.stringify(failed).includes('private'));
    assert.equal((await viewer.get(path + '/' + first.id)).body.data.report.engine, fixture.engine);
    for (let i = 0; i < 8; i++) await agent.post(path).send({}).expect(201);
    assert.equal((await viewer.get(path)).body.data.length, 8);
    await viewer.get(path + '/' + first.id).expect(404);
  } finally {
    release();
    await app.close();
  }
}
test('SQLite mount report isolation, role checks, partial reports and retention', () => verify());
test(
  'PostgreSQL mount report isolation, role checks, partial reports and retention',
  { skip: !postgresTestUrl },
  () => withIsolatedPostgres(postgresTestUrl!, verify),
);
