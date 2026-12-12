const assert = require('node:assert/strict');
const { createHash, generateKeyPairSync } = require('node:crypto');
const { once } = require('node:events');
const { Server, utils } = require('ssh2');

// capture.cjs seeds this server and encrypts its password with the frozen
// release's CredentialsService. Change only the endpoint for this local probe.
module.exports = async function checkHistoricalCredential({
  db,
  origin,
  request,
  admin,
  credential,
}) {
  const password = 'synthetic-only';
  const fixture = await db
    .selectFrom('servers')
    .select(['id', 'host', 'port', 'host_key_fingerprint'])
    .where('credential_id', '=', credential)
    .executeTakeFirstOrThrow();
  const key = generateKeyPairSync('rsa', { modulusLength: 2048 }).privateKey.export({
    type: 'pkcs1',
    format: 'pem',
  });
  const fingerprint = createHash('sha256').update(utils.parseKey(key).getPublicSSH()).digest('hex');
  const clients = new Set();
  let probes = 0;
  const ssh = new Server({ hostKeys: [key] }, (c) => {
    clients.add(c);
    c.on('error', () => {}).on('close', () => clients.delete(c));
    c.on('authentication', (auth) => {
      if (auth.method === 'password' && auth.username === 'fixture' && auth.password === password)
        auth.accept();
      else auth.reject(['password']);
    });
    c.on('ready', () =>
      c.on('session', (accept) =>
        accept().on('exec', (run) => {
          probes++;
          const out = run();
          out.write('Linux fixture\nVEYOPS_OS="fixture ' + password + '"\n');
          out.exit(0);
          out.end();
        }),
      ),
    );
  });
  ssh.listen(0, '127.0.0.1');
  await once(ssh, 'listening');
  try {
    await db
      .updateTable('servers')
      .set({
        host: '127.0.0.1',
        port: ssh.address().port,
        host_key_fingerprint: fingerprint,
      })
      .where('id', '=', fixture.id)
      .execute();
    const response = await request(
      origin,
      '/credentials/' + credential + '/usage/check',
      admin,
      'POST',
      {
        kind: 'server',
        target: fixture.id,
      },
    );
    assert.equal(response.status, 201);
    assert.equal((await response.json()).data.status, 'VERIFIED');
    assert.equal(probes, 1);
    for (const path of [
      '/credentials',
      '/credentials/' + credential + '/usage',
      '/servers/' + fixture.id,
      '/audit',
    ]) {
      const visible = await request(origin, path, admin);
      assert.equal(visible.status, 200);
      assert.ok(
        !(await visible.text()).includes(password),
        'unredacted historical credential at ' + path,
      );
    }
  } finally {
    for (const client of clients) client.end();
    await new Promise((resolve) => ssh.close(resolve));
    await db
      .updateTable('servers')
      .set({
        host: fixture.host,
        port: fixture.port,
        host_key_fingerprint: fixture.host_key_fingerprint,
      })
      .where('id', '=', fixture.id)
      .execute();
  }
};
