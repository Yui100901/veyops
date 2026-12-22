const assert = require('node:assert/strict');
const { randomUUID, generateKeyPairSync, createHash } = require('node:crypto');
const { once } = require('node:events');
const { Server, utils } = require('ssh2');

async function account({ browser, origin, post }, username, role, restricted = false) {
  const password = randomUUID();
  const user = await post('users', { username, password, role, restricted });
  const context = await browser.newContext({ baseURL: origin });
  const submit = async (path, data, code) => {
    const result = await context.request.post('/api/v1/' + path, { data });
    assert.equal(result.status(), code, path);
  };
  await submit('auth/login', { username, password }, 201);
  const newPassword = randomUUID();
  await submit('auth/change-password', { currentPassword: password, newPassword }, 200);
  await submit('auth/login', { username, password: newPassword }, 201);
  const page = await context.newPage();
  page.setDefaultTimeout(5500);
  return {
    context,
    page,
    user,
    login: () => submit('auth/login', { username, password: newPassword }, 201),
  };
}

async function withSSH(post, run, name = '本地 SSH') {
  return withSSHServer(name, async ({ credentialInput, ...peer }) => {
    const credential = await post('credentials', credentialInput);
    await run({ ...peer, credential });
  });
}
async function withSSHServer(name, run, respond) {
  const key = generateKeyPairSync('rsa', { modulusLength: 2048 }).privateKey.export({
    type: 'pkcs1',
    format: 'pem',
  });
  const password = randomUUID();
  const credentialInput = {
    name,
    type: 'SSH_PASSWORD',
    secret: { password },
  };
  const clients = new Set();
  const dispatched = [];
  const server = new Server({ hostKeys: [key] }, (client) => {
    clients.add(client);
    client.on('close', () => clients.delete(client)).on('error', () => {});
    client
      .on('authentication', (auth) => {
        if (auth.method === 'password' && auth.password === password) auth.accept();
        else auth.reject(['password']);
      })
      .on('ready', () =>
        client.on('session', (accept) =>
          accept()
            .on('pty', (ok) => ok())
            .on('exec', (open, _reject, info) => {
              const channel = open();
              channel.on('error', () => {});
              dispatched.push(info.command);
              const output = respond ? respond(info.command, channel) : 'Linux\nVEYOPS_OS=Linux\n';
              if (output === null) return; // The fixture owns this channel until the peer disconnects.
              channel.write(output);
              channel.exit(0);
              channel.end();
            }),
        ),
      );
  });
  server.listen(0, '127.0.0.1');
  await once(server, 'listening');
  try {
    const fingerprint = createHash('sha256')
      .update(utils.parseKey(key).getPublicSSH())
      .digest('hex');
    await run({ credentialInput, port: server.address().port, dispatched, fingerprint });
  } finally {
    for (const client of clients) client.end();
    server.close();
  }
}

async function verifyServer({ page, post, get }, name = '主服务器') {
  await withSSH(post, async ({ credential, port, dispatched }) => {
    await page.goto('/#/nodes?new=node');
    await page.getByLabel('节点类型', { exact: true }).selectOption('server@1');
    await page.getByRole('link', { name: '继续接入服务器' }).click();
    await page.locator('input[name=name]').fill(name);
    await page.locator('input[name=host]').fill('127.0.0.1');
    await page.locator('input[name=port]').fill(String(port));
    await page.locator('select[name=credentialId]').selectOption(credential.id);
    await page.getByRole('button', { name: '探测 SSH 指纹' }).click();
    await page.getByLabel('确认接受此主机指纹').check();
    await page.getByRole('button', { name: '保存并验证登录' }).click();
    await page
      .getByText(name + ' 连接正常', { exact: false })
      .first()
      .waitFor();
    assert.ok(dispatched.length > 0);
    assert.equal(
      (await get('nodes?typeId=server')).items.find((n) => n.name === name).connectionStatus,
      'ONLINE',
    );
  });
  console.log('PASS server fingerprint, credential and SSH login');
}
module.exports = { account, verifyServer, withSSH, withSSHServer };
