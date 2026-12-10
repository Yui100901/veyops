const assert = require('node:assert/strict');
const { execFileSync } = require('node:child_process');
const { createHash, randomBytes, randomUUID } = require('node:crypto');
const { once } = require('node:events');
const { mkdtemp, rm } = require('node:fs/promises');
const http = require('node:http');
const net = require('node:net');
const { tmpdir } = require('node:os');
const { join } = require('node:path');
const { DatabaseSync } = require('node:sqlite');
const { setTimeout: delay } = require('node:timers/promises');
const { Server, utils } = require('ssh2');
const { workerGateway } = require('../go-wave3/gateway.cjs');

async function until(read) {
  for (let i = 0; i < 300; i++) {
    const value = read();
    if (value) return value;
    await delay(100);
  }
  throw Error('Timed out waiting for the Engine or the durable receipt');
}

async function main() {
  const dir = await mkdtemp(join(tmpdir(), 'recreation-crash-'));
  const binary = process.env.VEYOPS_BINARY;
  const socket = process.env.TEST_DOCKER_SOCKET;
  assert.ok(binary && socket);
  const docker = (...args) =>
    execFileSync('docker', ['--host', 'unix://' + socket, ...args], { encoding: 'utf8' }).trim();
  const key = utils.generateKeyPairSync('ed25519');
  const password = randomUUID();
  const server = randomUUID();
  const clients = new Set();
  let phase, receipt, intercepted, created, gateway, db;
  const proxy = http.createServer((req, res) => {
    const remote = http.request({ socketPath: socket, path: req.url, method: req.method, headers: req.headers }, (reply) => {
      const url = new URL(req.url, 'http://fixture');
      const create = url.pathname.endsWith('/containers/create') && url.searchParams.get('name') === 'veyops-next-' + receipt;
      const rename = url.pathname.endsWith('/rename') && url.searchParams.get('name') === 'veyops-previous-' + receipt;
      if (create) created++;
      if (reply.statusCode < 300 && ((phase === 'create' && create) || (phase === 'rename' && rename))) {
        // The daemon has already committed. Withhold the response until serve is killed.
        reply.resume();
        intercepted = true;
        return;
      }
      res.writeHead(reply.statusCode, reply.headers);
      reply.pipe(res);
    });
    remote.on('error', () => res.destroy());
    req.pipe(remote);
  });
  const ssh = new Server({ hostKeys: [key.private] }, (client) => {
    clients.add(client);
    client.on('error', () => {}).on('close', () => clients.delete(client));
    client.on('authentication', (auth) =>
      auth.method === 'password' && auth.password === password ? auth.accept() : auth.reject(['password']),
    );
    client.on('openssh.streamlocal', (accept, reject, info) => {
      if (info.socketPath !== socket) return reject();
      const channel = accept();
      const peer = net.connect(proxy.address().port, '127.0.0.1');
      peer.on('error', () => channel.destroy());
      channel.on('error', () => peer.destroy()).on('close', () => peer.destroy());
      channel.pipe(peer).pipe(channel);
    });
  });
  try {
    await Promise.all([proxy, ssh].map(async (listener) => {
      listener.listen(0, '127.0.0.1');
      await once(listener, 'listening');
    }));
    Object.assign(process.env, { DATABASE_CLIENT: 'sqlite', DATABASE_PATH: join(dir, 'app.db'), DATA_DIR: dir,
      ENCRYPTION_KEY: randomBytes(32).toString('hex'), ADMIN_PASSWORD: randomUUID(), COOKIE_SECURE: 'false' });
    execFileSync(binary, ['migrate']);
    db = new DatabaseSync(process.env.DATABASE_PATH);
    db.exec('PRAGMA busy_timeout=5000');
    gateway = await workerGateway(binary, 'http://127.0.0.1:1', 'auth,credentials,container-recreation');
    let cookie = '';
    async function post(path, body) {
      const response = await fetch(gateway.origin + '/api/v1/' + path, {
        method: 'POST', headers: { cookie, 'content-type': 'application/json' }, body: JSON.stringify(body),
      });
      const result = await response.json();
      assert.ok(response.ok, path + ' ' + JSON.stringify(result));
      if (response.headers.has('set-cookie')) cookie = response.headers.getSetCookie()[0].split(';')[0];
      return result.data;
    }
    await post('auth/login', { username: 'root', password: process.env.ADMIN_PASSWORD });
    const newPassword = randomUUID();
    await post('auth/change-password', { currentPassword: process.env.ADMIN_PASSWORD, newPassword });
    await post('auth/login', { username: 'root', password: newPassword });
    const credential = await post('credentials', { name: 'fixture', type: 'SSH_PASSWORD', secret: { password } });
    db.prepare('insert into servers(id,name,host,port,username,docker_socket_path,credential_id,host_key_fingerprint,created_at,updated_at) values(?,?,?,?,?,?,?,?,?,?)')
      .run(server, 'fixture', '127.0.0.1', ssh.address().port, 'fixture', socket, credential.id,
        createHash('sha256').update(Buffer.from(key.public.split(' ')[1], 'base64')).digest('hex'), Date.now(), Date.now());
    const path = 'servers/' + server + '/container-recreations/';
    const image = process.env.TEST_DOCKER_IMAGE || 'busybox:1.36.1';
    for (const point of ['create', 'rename']) {
      const name = 'veyops-crash-' + randomUUID();
      const original = docker('run', '-d', '--name', name, '-v', '/data', image, 'sleep', '300');
      let foreign;
      try {
        docker('exec', original, 'touch', '/data/marker');
        receipt = (await post(path + 'preview', { containerId: original })).id;
        phase = point;
        created = 0;
        intercepted = false;
        await post(path + receipt + '/execute', {});
        await until(() => intercepted);
        await gateway.stop('SIGKILL');
        phase = undefined;
        const row = () => db.prepare('select * from container_recreations where id=?').get(receipt);
        assert.equal(row().step, point === 'create' ? 'CREATING' : 'RENAMING_ORIGINAL');
        const candidate = docker('inspect', '-f', '{{.Id}}', 'veyops-next-' + receipt);
        assert.equal(row().candidate_id, point === 'create' ? null : candidate);
        if (point === 'rename') {
          assert.equal(docker('inspect', '-f', '{{.Name}}', original), '/veyops-previous-' + receipt);
          foreign = docker('create', '--name', name, image, 'true');
        }
        // Expire the dead process's leases without waiting six minutes in CI.
        db.prepare('update container_recreations set updated_at=0 where id=?').run(receipt);
        db.prepare('update system_settings set updated_at=0 where key=?').run('worker:sqlite-owner');
        await gateway.start();
        if (foreign) {
          await until(() => row().status === 'NEEDS_RECOVERY');
          assert.equal(docker('inspect', '-f', '{{.Id}}', name), foreign);
          assert.equal(docker('inspect', '-f', '{{.Id}}', candidate), candidate);
          docker('rm', foreign);
          foreign = undefined;
          await post(path + receipt + '/recover', {});
        }
        await until(() => row().status === 'RESTORED');
        assert.equal(row().candidate_id, candidate);
        assert.equal(created, 1);
        assert.equal(docker('ps', '-aq', '--filter', 'label=io.veyops.recreation=' + receipt), '');
        assert.equal(docker('inspect', '-f', '{{.Id}} {{.State.Running}}', name), original + ' true');
        docker('exec', original, 'test', '-e', '/data/marker');
      } finally {
        for (const id of [original, foreign, ...docker('ps', '-aq', '--filter', 'label=io.veyops.recreation=' + receipt).split('\n')].filter(Boolean)) {
          docker('rm', '-fv', id);
        }
      }
    }
  } finally {
    await gateway?.stop();
    db?.close();
    for (const client of clients) client.end();
    ssh.close();
    proxy.closeAllConnections();
    proxy.close();
    await rm(dir, { recursive: true, force: true });
  }
}
main().catch((error) => { console.error(error); process.exitCode = 1; });
