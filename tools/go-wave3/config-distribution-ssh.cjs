const assert = require('node:assert/strict');
const { execFileSync } = require('node:child_process');
const { randomBytes, randomUUID } = require('node:crypto');
const { mkdtemp, readFile, rm } = require('node:fs/promises');
const { tmpdir } = require('node:os');
const { join } = require('node:path');
const { setTimeout: delay } = require('node:timers/promises');
const { workerGateway } = require('./gateway.cjs');

const remoteFile = '/fixture/config.json';
const candidate = '{"revision":"next"}';
const prior = (name) => JSON.stringify({ original: name });
const docker = (...args) => execFileSync('docker', args, { encoding: 'utf8' }).trim();
const startSSH = (id) =>
  docker(
    'exec',
    id,
    '/usr/sbin/sshd',
    '-f',
    '/dev/null',
    '-h',
    '/run/fixture-key',
    '-o',
    'PidFile=/run/fixture-sshd.pid',
    '-o',
    'AuthorizedKeysFile=/etc/fixture.pub',
    '-o',
    'AuthenticationMethods=publickey',
    '-o',
    'AllowUsers=fixture',
  );

async function verify(driver, url) {
  const binary = process.env.VEYOPS_BINARY;
  const image = process.env.VEYOPS_CONFIG_SSH_IMAGE;
  assert.ok(binary && image, 'VEYOPS_BINARY and VEYOPS_CONFIG_SSH_IMAGE are required');
  const data = await mkdtemp(join(tmpdir(), 'veyops-config-ssh-'));
  const containers = [];
  let gateway;
  try {
    Object.assign(process.env, {
      DATABASE_CLIENT: driver,
      DATABASE_URL: url || '',
      DATABASE_PATH: join(data, 'app.db'),
      DATA_DIR: data,
      ENCRYPTION_KEY: randomBytes(32).toString('hex'),
      ADMIN_PASSWORD: randomUUID(),
      COOKIE_SECURE: 'false',
    });
    execFileSync(binary, ['migrate']);
    gateway = await workerGateway(
      binary,
      'http://127.0.0.1:1',
      'auth,credentials,servers,config-file-results,task-logs',
    );
    let cookie = '';
    async function request(path, body, expected = body ? 201 : 200) {
      const response = await fetch(gateway.origin + '/api/v1/' + path, {
        method: body ? 'POST' : 'GET',
        headers: { cookie, 'content-type': 'application/json' },
        body: body && JSON.stringify(body),
      });
      const result = await response.json();
      assert.equal(response.status, expected, path + ' ' + (result.message || response.status));
      if (response.headers.has('set-cookie'))
        cookie = response.headers.getSetCookie()[0].split(';')[0];
      return result.data;
    }
    await request('auth/login', { username: 'root', password: process.env.ADMIN_PASSWORD });
    const newPassword = randomUUID();
    await request(
      'auth/change-password',
      { currentPassword: process.env.ADMIN_PASSWORD, newPassword },
      200,
    );
    await request('auth/login', { username: 'root', password: newPassword });
    const clientKey = join(data, 'client');
    execFileSync('ssh-keygen', ['-q', '-t', 'ed25519', '-N', '', '-f', clientKey]);
    const credential = await request('credentials', {
      name: 'fixture',
      type: 'SSH_KEY',
      secret: { privateKey: await readFile(clientKey, 'utf8') },
    });
    async function machine(name) {
      const id = docker('create', '--tmpfs', '/fixture', '-p', '127.0.0.1::22', image);
      containers.push(id);
      docker('start', id);
      docker('cp', clientKey + '.pub', id + ':/etc/fixture.pub');
      docker('exec', id, 'chmod', '644', '/etc/fixture.pub');
      docker('exec', id, 'chown', 'fixture:fixture', '/fixture');
      docker('exec', id, 'ssh-keygen', '-q', '-t', 'ed25519', '-N', '', '-f', '/run/fixture-key');
      const write = (value) =>
        execFileSync('docker', ['exec', '-i', '-u', 'fixture', id, 'tee', remoteFile], {
          input: value,
        });
      const read = () => docker('exec', id, 'cat', remoteFile);
      const inode = () => docker('exec', id, 'stat', '-c', '%i', remoteFile);
      write(prior(name));
      startSSH(id);
      const port = Number(docker('port', id, '22/tcp').split(':').at(-1));
      const fingerprint = docker('exec', id, 'ssh-keygen', '-lf', '/run/fixture-key.pub').split(
        /\s+/,
      )[1];
      const server = await request('servers', {
        name,
        host: '127.0.0.1',
        port,
        username: 'fixture',
        credentialId: credential.id,
        hostKeyFingerprint: fingerprint,
      });
      return { id, serverId: server.id, read, write, inode };
    }
    async function finish(taskId, expected) {
      const end = Date.now() + 60_000;
      do {
        const page = await request('tasks/center');
        const row = page.items.find((task) => task.id === taskId);
        if (row?.finishedAt) {
          assert.equal(row.status, expected, taskId);
          return (await request('config-files/tasks/' + taskId)).targets;
        }
        await delay(100);
      } while (Date.now() < end);
      assert.fail('Timed out waiting for configuration task ' + taskId);
    }
    const a = await machine('A');
    const b = await machine('B');
    const aOriginal = a.inode();
    const ids = [a.serverId, b.serverId];
    const preview = await request('config-files/previews', {
      path: remoteFile,
      sensitive: true,
      validation: 'JSON',
      content: candidate,
      serverIds: ids,
    });
    assert.deepEqual(
      preview.targets.map((t) => [t.name, t.state]),
      [
        ['A', 'DIFFERENT'],
        ['B', 'DIFFERENT'],
      ],
    );
    docker('exec', b.id, 'sh', '-c', 'kill "$(cat /run/fixture-sshd.pid)"');
    const confirm = (previewId, serverIds) =>
      request('config-files/previews/' + previewId + '/confirm', {
        serverIds,
        createServerIds: [],
      });
    const first = await confirm(preview.id, ids);
    const firstPath = 'config-files/tasks/' + first.taskId;
    const partial = await finish(first.taskId, 'NEEDS_ATTENTION');
    assert.deepEqual(
      partial.map((t) => [t.serverId, t.status, t.canRetry]),
      [
        [a.serverId, 'APPLIED', false],
        [b.serverId, 'UNKNOWN', true],
      ],
    );
    assert.equal(a.read(), candidate);
    assert.equal(b.read(), prior('B'));
    const aInstalled = a.inode();

    startSSH(b.id);
    await request(firstPath + '/retry-preview', { serverIds: [a.serverId] }, 409);
    const retry = await request(firstPath + '/retry-preview', { serverIds: [b.serverId] });
    assert.deepEqual(
      retry.targets.map((t) => [t.serverId, t.state]),
      [[b.serverId, 'DIFFERENT']],
    );
    const second = await confirm(retry.id, [b.serverId]);
    const retried = await finish(second.taskId, 'SUCCESS');
    assert.deepEqual(
      retried.map((t) => [t.serverId, t.status]),
      [[b.serverId, 'APPLIED']],
    );
    assert.equal(b.read(), candidate);
    assert.equal(a.inode(), aInstalled, 'retry rewrote the successful host');

    const restoreA = await request(firstPath + '/restore', { serverId: a.serverId });
    const restored = await finish(restoreA.taskId, 'SUCCESS');
    assert.deepEqual(
      restored.map((t) => [t.serverId, t.status]),
      [[a.serverId, 'RESTORED']],
    );
    assert.equal(a.read(), prior('A'));
    assert.equal(a.inode(), aOriginal, 'restore must recover the matching backup inode');
    const manual = '{"revision":"operator edit"}';
    b.write(manual);
    const restoreB = await request('config-files/tasks/' + second.taskId + '/restore', {
      serverId: b.serverId,
    });
    const conflict = await finish(restoreB.taskId, 'FAILED');
    assert.deepEqual(
      conflict.map((t) => [t.serverId, t.status]),
      [[b.serverId, 'CONFLICT']],
    );
    assert.equal(b.read(), manual);
    console.log(
      driver,
      'two OpenSSH hosts passed distribution, isolated retry and guarded restore',
    );
  } finally {
    try {
      await gateway?.stop();
    } finally {
      try {
        if (containers.length) docker('rm', '-fv', ...containers);
      } finally {
        await rm(data, { recursive: true, force: true });
      }
    }
  }
}

async function main() {
  if (process.argv[2] === 'sqlite') return verify('sqlite');
  assert.equal(process.argv[2], 'postgres');
  assert.ok(process.env.VEYOPS_TEST_POSTGRES_URL);
  const { withIsolatedPostgres } = require('../../apps/api/dist/tests/helpers/isolated-postgres');
  await withIsolatedPostgres(process.env.VEYOPS_TEST_POSTGRES_URL, (url) =>
    verify('postgres', url),
  );
}
main().catch((error) => {
  console.error(error);
  process.exitCode = 1;
});
