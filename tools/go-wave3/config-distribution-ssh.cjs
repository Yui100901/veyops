const assert = require('node:assert/strict');
const { execFileSync, spawnSync } = require('node:child_process');
const { randomBytes, randomUUID } = require('node:crypto');
const { mkdtemp, readFile, rm, writeFile } = require('node:fs/promises');
const { tmpdir } = require('node:os');
const { join } = require('node:path');
const { setTimeout: delay } = require('node:timers/promises');
const { workerGateway } = require('./gateway.cjs');

const remoteFile = '/fixture/config.json';
const candidate = '{"revision":"next"}';
const prior = (name) => JSON.stringify({ original: name });
const docker = (...args) => execFileSync('docker', args, { encoding: 'utf8' }).trim();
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
      'auth,credentials,servers,config-file-results,task-logs,monitor-snapshots',
    );
    let cookie = '';
    async function request(path, body, expected = body ? 201 : 200, method = body ? 'POST' : 'GET') {
      const response = await fetch(gateway.origin + '/api/v1/' + path, {
        method,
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
      const authorized = '/home/fixture/.ssh/authorized_keys';
      docker('cp', clientKey + '.pub', id + ':' + authorized);
      docker('exec', id, 'chown', 'fixture:fixture', authorized);
      docker('exec', id, 'chmod', '600', authorized);
      docker('exec', id, 'chown', 'fixture:fixture', '/fixture');
      docker('exec', id, 'ssh-keygen', '-q', '-t', 'ed25519', '-N', '', '-f', '/run/fixture-key');
      const write = (value) =>
        execFileSync('docker', ['exec', '-i', '-u', 'fixture', id, 'tee', remoteFile], {
          input: value,
        });
      const read = () => docker('exec', id, 'cat', remoteFile);
      const inode = () => docker('exec', id, 'stat', '-c', '%i', remoteFile);
      write(prior(name));
      const port = Number(docker('port', id, '22/tcp').split(':').at(-1));
      const knownHosts = join(data, 'known-host-' + name);
      const publicKey = docker('exec', id, 'cat', '/run/fixture-key.pub');
      await writeFile(knownHosts, '[127.0.0.1]:' + port + ' ' + publicKey + '\n');
      async function start() {
        docker(
          'exec',
          '-d',
          id,
          '/usr/sbin/sshd',
          '-D',
          '-E',
          '/run/fixture-sshd.log',
          '-f',
          '/etc/ssh/fixture.conf',
        );
        let error;
        for (let attempt = 0; attempt < 20; attempt++) {
          const probe = spawnSync(
            'ssh',
            [
              '-F',
              '/dev/null',
              '-o',
              'BatchMode=yes',
              '-o',
              'IdentitiesOnly=yes',
              '-o',
              'StrictHostKeyChecking=yes',
              '-o',
              'UserKnownHostsFile=' + knownHosts,
              '-o',
              'ConnectTimeout=2',
              '-i',
              clientKey,
              '-p',
              String(port),
              'fixture@127.0.0.1',
              'python3 -I -S -c "import configparser, ctypes"',
            ],
            { encoding: 'utf8', timeout: 4000 },
          );
          if (probe.status === 0) return;
          error = probe.stderr || String(probe.error);
          await delay(100);
        }
        assert.fail(
          'OpenSSH host ' +
            name +
            ': ' +
            error +
            '\n' +
            docker('exec', id, 'tail', '-12', '/run/fixture-sshd.log'),
        );
      }
      await start();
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
      return { id, serverId: server.id, port, fingerprint, read, write, inode, start };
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
    await request('monitoring/settings', { enabled: true, intervalSeconds: 3600 }, 200, 'PATCH');
    const refreshPath = 'monitoring/servers/' + a.serverId + '/refresh';
    const observation = await request(refreshPath, {});
    assert.equal(observation.status, 'OK', observation.error);
    assert.ok(observation.metrics.disks.some(({ mount }) => mount === '/'));
    assert.equal((await request(refreshPath, {})).sampledAt, observation.sampledAt);
    await request('monitoring/settings', { enabled: false }, 200, 'PATCH');
    if (driver === 'sqlite')
      await require('../go-wave6/target-git.cjs').verifyTargetGit(binary, a, clientKey);
    if (driver === 'sqlite') {
      await require('../go-wave6/workspace-command.cjs').verifyWorkspaceCommand(
        binary,
        {
          id: a.serverId,
          name: 'A',
          host: '127.0.0.1',
          username: 'fixture',
          port: a.port,
          credentialId: credential.id,
          credentialNonce: 'fixture',
          hostKeyFingerprint: a.fingerprint,
        },
        await readFile(clientKey, 'utf8'),
        '/fixture/work',
      );
    }
    // Observe remote dispatch before cancelling through the Go HTTP entry point.
    const commandTask = await request('commands/execute', {
      serverIds: [a.serverId],
      confirmed: true,
      command: 'echo started >> /fixture/cancel-dispatch; sleep 60',
    });
    const taskPath = 'tasks/' + commandTask.id;
    const dispatched = () =>
      spawnSync('docker', ['exec', a.id, 'test', '-s', '/fixture/cancel-dispatch']).status === 0;
    for (let i = 0; i < 80 && !dispatched(); i++) await delay(250);
    assert.ok(dispatched(), 'worker must reach the real SSH target');
    assert.equal((await request(taskPath + '/cancel', {})).status, 'CANCEL_REQUESTED');
    let final = await request(taskPath);
    for (let i = 0; i < 80 && final.status === 'CANCEL_REQUESTED'; i++) {
      await delay(250);
      final = await request(taskPath);
    }
    assert.ok(['CANCELLED', 'NEEDS_ATTENTION'].includes(final.status), final.status);
    assert.equal(docker('exec', a.id, 'cat', '/fixture/cancel-dispatch'), 'started');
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

    await b.start();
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
  } catch (error) {
    for (const id of containers) {
      const log = spawnSync('docker', ['exec', id, 'tail', '-12', '/run/fixture-sshd.log'], {
        encoding: 'utf8',
      });
      if (log.stdout) console.error(log.stdout.trimEnd());
    }
    throw error;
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
