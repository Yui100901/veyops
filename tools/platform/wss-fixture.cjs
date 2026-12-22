const { join, dirname } = require('node:path');
const { execFileSync, spawn } = require('node:child_process');
const net = require('node:net');
const { once } = require('node:events');
const { randomBytes } = require('node:crypto');
const { createInterface } = require('node:readline');
const assert = require('node:assert/strict');
const { eventually } = require('./fixture.cjs');
const { bind } = require('./lighting.cjs');

async function withClients(root, trust, verify) {
  const timer = net.createServer().listen(0, '127.0.0.1');
  await once(timer, 'listening');
  const address = '127.0.0.1:' + timer.address().port;
  await new Promise((resolve) => timer.close(resolve));
  const env = {
    ...trust,
    VEYOPS_WSS_ADDR: address,
    VEYOPS_WSS_CERT: trust.SSL_CERT_FILE,
    VEYOPS_WSS_KEY: join(dirname(trust.SSL_CERT_FILE), 'key.pem'),
  };
  const client = process.env.WSS_CLIENT || join(root, 'client');
  if (!process.env.WSS_CLIENT)
    execFileSync('go', ['build', '-o', client, './tools/platform/wssclient']);
  const keys = new Set();
  async function register(ctx, node, action, report) {
    const token = randomBytes(24).toString('hex');
    keys.add(token);
    const credential = await ctx.post('credentials', {
      type: 'API_KEY',
      name: 'Client ' + node.externalId,
      secret: { apiKey: token },
    });
    const ep = await ctx.post('node-wss', {
      name: node.name,
      credentialId: credential.id,
      config: { externalId: node.externalId, purposes: ['REPORT', 'RECEIPT', 'DISPATCH'] },
    });
    const route = (purpose) => ({ endpointId: ep.id, externalId: node.externalId, purpose });
    await bind(ctx, node, report, [route('REPORT')]);
    await bind(ctx, node, action, [route('DISPATCH'), route('RECEIPT')]);
    return () => connect({ ...node, connectPath: ep.connectPath }, token, true, action, report);
  }
  const logs = [];
  const capture = (b) => logs.push(b.toString());
  const children = [];
  const connect = async (d, token, manual = true, action = '', report = '') => {
    keys.add(token);
    const child = spawn(client, [], {
      env: {
        ...process.env,
        ...trust,
        VEYOPS_DEVICE_HOST: 'peer.invalid',
        VEYOPS_DEVICE_URL: 'wss://' + address + d.connectPath,
        VEYOPS_DEVICE_EXTERNAL_ID: d.externalId,
        VEYOPS_DEVICE_TOKEN: token,
        VEYOPS_DEVICE_ACTION: action,
        VEYOPS_DEVICE_REPORT: report,
        VEYOPS_DEVICE_MANUAL: manual ? '1' : '0',
      },
    });
    children.push(child);
    child.stdin.on('error', () => {});
    const messages = [];
    child.stderr.on('data', capture);
    createInterface({ input: child.stdout }).on('line', (s) => messages.push(JSON.parse(s)));
    const read = (type) =>
      eventually(() => {
        const n = messages.findIndex((m) => m.type === type || m.type === 'ERROR');
        if (n !== -1) {
          const m = messages.splice(n, 1)[0];
          assert.equal(m.type, type, 'unexpected reply ' + m.type + ' ' + (m.code || ''));
          return m;
        }
        if (child.exitCode != null || child.signalCode)
          throw Error('device exited while waiting for ' + type);
      });
    const welcome = await read('WELCOME');
    return {
      child,
      messages,
      welcome,
      read,
      send: (m) => child.stdin.write(JSON.stringify(m) + '\n'),
    };
  };
  try {
    await verify({ env, connect, register, address, capture });
    for (const key of keys) assert.ok(!logs.join('').includes(key));
  } finally {
    await Promise.all(
      children.map(async (child) => {
        if (child.exitCode != null || child.signalCode) return;
        const done = once(child, 'exit');
        child.kill();
        await done;
      }),
    );
  }
}
module.exports = { withClients };
