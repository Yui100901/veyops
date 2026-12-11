const assert = require('node:assert/strict');
const { execFileSync, spawnSync } = require('node:child_process');
const { randomUUID } = require('node:crypto');
const { readFile } = require('node:fs/promises');
const { join } = require('node:path');
const { setTimeout: delay } = require('node:timers/promises');

async function verifyTargetGit(binary, machine, keyFile) {
  const docker = (...args) => execFileSync('docker', args, { encoding: 'utf8' }).trim();
  const inside = (...args) => docker('exec', '-u', 'fixture', machine.id, ...args);
  docker('cp', join(__dirname, 'private-git.py'), machine.id + ':/tmp/private-git.py');
  docker('exec', '-d', '-u', 'fixture', machine.id, 'python3', '/tmp/private-git.py');
  for (let n = 0; n < 80; n++) {
    if (spawnSync('docker', ['exec', machine.id, 'test', '-s', '/fixture/git/port']).status === 0)
      break;
    await delay(100);
  }
  const port = inside('cat', '/fixture/git/port');
  const target = {
    host: '127.0.0.1',
    port: machine.port,
    username: 'fixture',
    hostKeyFingerprint: machine.fingerprint,
  };
  const credential = { privateKey: await readFile(keyFile, 'utf8') };
  const execute = (name, request, ok = true) => {
    const p = spawnSync(binary, ['target-git'], {
      input: JSON.stringify({
        target,
        credential,
        url: 'http://127.0.0.1:' + port + '/' + name + '.git',
        username: 'reader',
        password: name + '-fixture',
        ...request,
      }),
      encoding: 'utf8',
      timeout: 20000,
    });
    assert.doesNotMatch(p.stdout + p.stderr, /-fixture|PRIVATE KEY/);
    if (!ok) {
      assert.notEqual(p.status, 0);
      return;
    }
    assert.equal(p.status, 0, p.stderr);
    return JSON.parse(p.stdout);
  };
  const run = randomUUID(),
    dir = '/fixture/work/.runs/' + run;
  inside('mkdir', '-p', dir, '/fixture/work/' + run);
  for (const [name, mode, selected] of [
    ['frontend', 'BRANCH', ''],
    ['api', 'TAG', 'v1'],
  ]) {
    const receipt = execute(name, { action: 'resolve', mode, selected });
    assert.equal(
      receipt.commitSha,
      inside('git', '-C', '/fixture/git/' + name, 'rev-parse', 'HEAD'),
    );
    if (mode === 'BRANCH') assert.equal(receipt.branch, 'main');
    else assert.equal(receipt.tag, 'v1');
    execute(name, { action: 'resolve', mode, selected, password: 'different-token' }, false);
    inside(
      'git',
      '-C',
      '/fixture/git/' + name,
      '-c',
      'user.name=fixture',
      '-c',
      'user.email=ops@example.invalid',
      'commit',
      '--allow-empty',
      '-qm',
      'advanced',
    );
    inside(
      'git',
      '-C',
      '/fixture/git/' + name,
      'push',
      '-q',
      '/fixture/git/' + name + '.git',
      'main',
    );
    const file = { action: 'file', mode: 'COMMIT', selected: receipt.commitSha };
    const config = execute(name, { ...file, file: 'settings/release.env' });
    assert.equal(Buffer.from(config.content, 'base64').toString(), 'CHANNEL=' + name + '\n');
    assert.equal(execute(name, { ...file, file: 'absent.env' }).content, undefined);
    assert.equal(execute(name, { ...file, file: 'empty.env' }).content, '');
    for (const path of ['alias/release.env', 'alias', '../settings/release.env', 'oversize.env'])
      execute(name, { ...file, file: path }, false);
    const staging = dir + '/checkout-' + randomUUID();
    inside('mkdir', '-m', '700', staging);
    const checkout = execute(name, {
      action: 'checkout',
      mode: 'COMMIT',
      selected: receipt.commitSha,
      staging,
    });
    assert.equal(checkout.commitSha, receipt.commitSha);
    assert.equal(checkout.shallow, true);
    const dest = '/fixture/work/' + run + '/' + name;
    inside('mv', staging + '/repo', dest);
    assert.equal(inside('cat', dest + '/version'), name);
    assert.equal(inside('git', '-C', dest, 'rev-parse', 'HEAD'), receipt.commitSha);
    assert.equal(inside('stat', '-c', '%a', dest), '700');
  }
}
module.exports = { verifyTargetGit };
