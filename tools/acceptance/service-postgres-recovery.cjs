// Run after the API build on Linux with bwrap, Python, pg_dump/pg_restore/psql,
// OpenSSH sftp-server and two disposable, separately initialized PostgreSQL clusters.
// VEYOPS_TEST_PG_SOURCE and VEYOPS_TEST_PG_VERIFY are ephemeral admin URLs for this fixture.
const assert = require('node:assert/strict');
const { spawn } = require('node:child_process');
const { once } = require('node:events');
const { randomUUID, randomBytes, generateKeyPairSync, createHash } = require('node:crypto');
const { mkdtemp, mkdir, readFile, writeFile, readdir, rm } = require('node:fs/promises');
const { join } = require('node:path');
const { tmpdir } = require('node:os');
const { Pool } = require('pg');
const { Server, utils } = require('ssh2');
require('reflect-metadata');
const { SshService } = require('../../apps/api/dist/infrastructure/ssh/ssh.service');
const {
  PostgresProtectionEngine,
} = require('../../apps/api/dist/modules/service-protection/postgres-protection-engine');
const { shellQuote } = require('../../apps/api/dist/modules/pipelines/pipeline.validation');
const {
  postgresProtectionAgent,
} = require('../../apps/api/dist/modules/service-protection/postgres-protection-agent');
const fixedCommand =
  '. /dev/stdin || exit $?\nexec python3 -I -S -c ' + shellQuote(postgresProtectionAgent);

async function endpoint(root, name, password) {
  const dir = join(root, name);
  await mkdir(dir);
  await mkdir(join(dir, 'tmp'));
  await mkdir(join(dir, 'vault'));
  await writeFile(join(dir, 'machine'), randomBytes(16).toString('hex') + '\n');
  const key = generateKeyPairSync('rsa', { modulusLength: 2048 })
    .privateKey.export({ type: 'pkcs1', format: 'pem' })
    .toString();
  const clients = new Set(),
    processes = new Set();
  const server = new Server({ hostKeys: [key] }, (client) => {
    clients.add(client);
    client.on('error', () => {});
    client.on('close', () => clients.delete(client));
    client.on('authentication', (ctx) =>
      ctx.method === 'password' && ctx.username === 'ops' && ctx.password === password
        ? ctx.accept()
        : ctx.reject(),
    );
    client.on('ready', () =>
      client.on('session', (accept) => {
        const session = accept();
        function serve(stream, cmd) {
          const child = spawn(
            'bwrap',
            [
              '--unshare-user',
              '--uid',
              '0',
              '--gid',
              '0',
              '--ro-bind',
              '/',
              '/',
              '--bind',
              join(dir, 'tmp'),
              '/tmp',
              ...(name === 'storage' ? ['--bind', join(dir, 'vault'), '/tmp/backup-store'] : []),
              '--ro-bind',
              join(dir, 'machine'),
              '/etc/machine-id',
              '--dev',
              '/dev',
              '--',
              ...cmd,
            ],
            { stdio: ['pipe', 'pipe', 'pipe'] },
          );
          processes.add(child);
          child.stdin.on('error', () => {});
          stream.pipe(child.stdin);
          child.stdout.on('data', (chunk) => stream.write(chunk));
          child.stderr.on('data', (chunk) => stream.stderr.write(chunk));
          child.on('close', (code) => {
            processes.delete(child);
            stream.exit(code ?? 1);
            stream.end();
          });
        }
        session.on('exec', (accept, reject, info) =>
          info.command === fixedCommand
            ? // OpenSSH provides a real pipe, unlike Node's default child.stdin socketpair.
              serve(accept(), ['/bin/sh', '-c', 'cat | /bin/sh -c "$1"', 'sh', fixedCommand])
            : reject(),
        );
        session.on('subsystem', (accept, reject, info) =>
          info.name === 'sftp'
            ? serve(accept(), [
                process.env.VEYOPS_TEST_SFTP_SERVER || '/usr/lib/openssh/sftp-server',
              ])
            : reject(),
        );
      }),
    );
  });
  server.listen(0, '127.0.0.1');
  await once(server, 'listening');
  return {
    dir,
    target: {
      id: randomUUID(),
      name,
      host: '127.0.0.1',
      port: server.address().port,
      username: 'ops',
      credentialId: 'ssh',
      hostKeyFingerprint: createHash('sha256')
        .update(utils.parseKey(key).getPublicSSH())
        .digest('hex'),
    },
    async close() {
      for (const child of processes) child.kill();
      for (const conn of clients) conn.end();
      await new Promise((ok) => server.close(ok));
    },
  };
}

async function run() {
  const sourceAdmin = new URL(process.env.VEYOPS_TEST_PG_SOURCE),
    verifyAdmin = new URL(process.env.VEYOPS_TEST_PG_VERIFY);
  for (const u of [sourceAdmin, verifyAdmin])
    assert.ok(
      ['127.0.0.1', 'localhost'].includes(u.hostname),
      'use disposable loopback test clusters',
    );
  const sourcePool = new Pool({ connectionString: sourceAdmin.href }),
    verifyPool = new Pool({ connectionString: verifyAdmin.href });
  const cluster = async (pool) =>
    (await pool.query('select system_identifier::text as id from pg_control_system()')).rows[0].id;
  const sourceSystem = await cluster(sourcePool),
    verifySystem = await cluster(verifyPool);
  assert.notEqual(
    sourceSystem,
    verifySystem,
    'the fixture needs two physically independent clusters',
  );
  const suffix = randomBytes(8).toString('hex'),
    business = 'ops_business_' + suffix,
    reader = 'ops_reader_' + suffix,
    verifier = 'ops_verify_' + suffix;
  const password = randomBytes(24).toString('hex'),
    marker = randomUUID();
  const dbUrl = new URL(sourceAdmin);
  dbUrl.pathname = '/' + business;
  const db = new Pool({ connectionString: dbUrl.href });
  const root = await mkdtemp(join(tmpdir(), 'veyops-business-fixture-')),
    endpoints = [];
  let businessCreated = false,
    readerCreated = false,
    verifierCreated = false;
  try {
    await sourcePool.query('create database ' + business + ' template template0');
    businessCreated = true;
    await sourcePool.query('create role ' + reader + " login password '" + password + "'");
    readerCreated = true;
    await db.query('create table public.orders (marker text primary key)');
    await db.query('insert into public.orders values ($1)', [marker]);
    await db.query('grant select on public.orders to ' + reader);
    await db.query('grant execute on function pg_catalog.pg_control_system() to ' + reader);
    await verifyPool.query(
      'create role ' + verifier + " login createdb password '" + password + "'",
    );
    verifierCreated = true;
    await verifyPool.query(
      'grant execute on function pg_catalog.pg_control_system() to ' + verifier,
    );
    const before = await db.query('select xmin::text as xmin, marker from public.orders');
    const creds = {
      decrypt: async (id) =>
        id === 'ssh'
          ? { password }
          : id === 'source'
            ? { username: reader, password }
            : id === 'verify'
              ? { username: verifier, password }
              : {
                  username: decodeURIComponent(sourceAdmin.username),
                  password: decodeURIComponent(sourceAdmin.password),
                },
    };
    const ssh = new SshService(creds),
      engine = new PostgresProtectionEngine(ssh, creds);
    for (const n of ['source', 'storage', 'verification'])
      endpoints.push(await endpoint(root, n, password));
    const [s, v, t] = endpoints,
      src = {
        target: s.target,
        port: Number(sourceAdmin.port),
        database: business,
        credentialId: 'source',
      };
    const validation = {
      target: t.target,
      port: Number(verifyAdmin.port),
      database: decodeURIComponent(verifyAdmin.pathname.slice(1)),
      credentialId: 'verify',
    };
    const vault = { target: v.target, directory: '/tmp/backup-store' },
      check = { schema: 'public', table: 'orders', column: 'marker', value: marker };
    const refused = (code) => (error) =>
      error.code === code && !error.message.includes(password) && !error.message.includes(marker);
    await assert.rejects(
      engine.backup(randomUUID(), src, { ...vault, target: { ...s.target, id: randomUUID() } }),
      refused('ISOLATION_FAILED'),
    );
    const copy = await engine.backup(randomUUID(), src, vault);
    assert.equal(copy.sourceSystemId, sourceSystem);
    assert.ok(copy.size > 1000);
    const file = join(v.dir, 'vault', '.veyops-postgres', copy.id + '.dump');
    const bytes = await readFile(file);
    assert.equal(createHash('sha256').update(bytes).digest('hex'), copy.sha256);
    const report = await engine.verify(copy, vault, validation, check, src);
    assert.equal(report.systemId, verifySystem);
    assert.equal(
      (
        await verifyPool.query('select datname from pg_database where datname=$1', [
          report.database,
        ])
      ).rowCount,
      0,
    );
    // Different SSH host, same real PostgreSQL cluster: even an administrative login cannot create a drill here.
    await assert.rejects(
      engine.verify(copy, vault, { ...src, target: t.target }, check, src),
      refused('ISOLATION_FAILED'),
    );
    // Production was repointed since export. The validation cluster now serves production through an alias endpoint.
    await assert.rejects(
      engine.verify(copy, vault, validation, check, { ...validation, target: s.target }),
      refused('ISOLATION_FAILED'),
    );
    await assert.rejects(
      engine.verify(copy, vault, validation, { ...check, value: 'absent' }, src),
      refused('CHECK_FAILED'),
    );
    assert.deepEqual(
      (await db.query('select xmin::text as xmin, marker from public.orders')).rows,
      before.rows,
    );
    assert.equal(
      (
        await verifyPool.query(
          "select count(*)::int n from pg_database where datname like 'veyops_verify_%'",
        )
      ).rows[0].n,
      0,
    );
    await writeFile(file, Buffer.concat([bytes, Buffer.from('x')]));
    await assert.rejects(
      engine.verify(copy, vault, validation, check, src),
      refused('INTEGRITY_FAILED'),
    );
    // A hash-valid file can still be unreadable by pg_restore. This is a restore
    // failure, distinct from digest corruption or a failed business marker.
    const invalid = Buffer.from('fixture: unreadable dump');
    await writeFile(file, invalid);
    const invalidCopy = {
      ...copy,
      sha256: createHash('sha256').update(invalid).digest('hex'),
      size: invalid.length,
    };
    await assert.rejects(
      engine.verify(invalidCopy, vault, validation, check, src),
      refused('RESTORE_FAILED'),
    );
    assert.equal(
      (
        await verifyPool.query(
          "select count(*)::int n from pg_database where datname like 'veyops_verify_%'",
        )
      ).rows[0].n,
      0,
    );
    await writeFile(file, bytes);
    // Simulate an interrupted off-host transfer. It must never be reported as an available copy.
    const broken = Object.create(ssh);
    broken.upload = async () => {
      throw new Error('test transport ' + password);
    };
    await assert.rejects(
      new PostgresProtectionEngine(broken, creds).backup(randomUUID(), src, vault),
      refused('STORAGE_FAILED'),
    );
    assert.deepEqual(await readdir(join(v.dir, 'vault', '.veyops-postgres')), [copy.id + '.dump']);
    assert.deepEqual(await readdir(join(s.dir, 'tmp')), []);
    assert.deepEqual(await readdir(join(t.dir, 'tmp')), []);
    await engine.remove(copy, vault);
    await engine.remove(copy, vault);
    assert.deepEqual(await readdir(join(v.dir, 'vault', '.veyops-postgres')), []);
    console.log(
      'PASS: real pg_dump and pg_restore across three authenticated SSH/SFTP endpoints, separate PostgreSQL clusters, read-only source, marker verification, same-cluster and changed-production guards, checksum corruption, unreadable archive, interrupted storage and retention removal.',
    );
  } finally {
    for (const ep of endpoints) await ep.close();
    await db.end();
    if (businessCreated) await sourcePool.query('drop database ' + business);
    if (readerCreated) await sourcePool.query('drop role ' + reader);
    if (verifierCreated) {
      await verifyPool.query(
        'revoke execute on function pg_catalog.pg_control_system() from ' + verifier,
      );
      await verifyPool.query('drop role ' + verifier);
    }
    await sourcePool.end();
    await verifyPool.end();
    await rm(root, { recursive: true, force: true });
  }
}
run().catch((err) => {
  console.error(err.message);
  process.exitCode = 1;
});
