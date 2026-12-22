const { execFileSync } = require('node:child_process');
const { randomBytes } = require('node:crypto');
const { mkdtemp, readFile, rm } = require('node:fs/promises');
const { createServer } = require('node:https');
const { networkInterfaces, tmpdir } = require('node:os');
const { join } = require('node:path');
const { withNodeApp } = require('./host.cjs');

// Ephemeral isolated gateway. The application must trust the certificate
// and dial the registered IP directly, even though the hostname is .invalid.
async function withGateway(verify, extra = {}) {
  return withPeer((peer, trust) => withNodeApp((ctx) => verify(ctx, peer), { ...trust, ...extra }));
}
async function withPeer(verify) {
  const address = Object.values(networkInterfaces())
    .flat()
    .find(
      (v) =>
        v.family === 'IPv4' &&
        !v.internal &&
        /^(10\.|192\.168\.|172\.(1[6-9]|2\d|3[01])\.)/.test(v.address),
    )?.address;
  if (!address) throw Error('Gateway smoke requires a private IPv4 interface');
  const dir = await mkdtemp(join(tmpdir(), 'veyops-gateway-'));
  const cert = join(dir, 'cert.pem'),
    key = join(dir, 'key.pem');
  const peer = {
    address,
    token: randomBytes(24).toString('hex'),
    health: 0,
    actions: [],
    respond: () => ({ status: 'ACCEPTED' }),
  };
  let server;
  try {
    execFileSync(
      'openssl',
      [
        'req',
        '-x509',
        '-newkey',
        'rsa:2048',
        '-nodes',
        '-days',
        '1',
        '-keyout',
        key,
        '-out',
        cert,
        '-subj',
        '/CN=peer.invalid',
        '-addext',
        'subjectAltName=DNS:peer.invalid',
      ],
      { stdio: 'ignore' },
    );
    server = createServer(
      { cert: await readFile(cert), key: await readFile(key) },
      async (req, res) => {
        if (req.headers.authorization !== 'Bearer ' + peer.token) {
          res.writeHead(401).end();
          return;
        }
        if (req.method === 'GET' && req.url === '/health') {
          peer.health++;
          res.writeHead(204).end();
          return;
        }
        if (req.method !== 'POST' || req.url !== '/actions') {
          res.writeHead(404).end();
          return;
        }
        try {
          let raw = '';
          for await (const chunk of req) {
            raw += chunk;
            if (raw.length > 32768) throw Error('size');
          }
          const action = JSON.parse(raw);
          peer.actions.push(action);
          const reply = await peer.respond(action);
          if (!reply) {
            res.destroy();
            return;
          }
          res
            .writeHead(200, { 'Content-Type': 'application/json' })
            .end(JSON.stringify({ operationId: action.operationId, ...reply }));
        } catch {
          res.writeHead(400).end();
        }
      },
    );
    await new Promise((resolve, reject) =>
      server.once('error', reject).listen(0, address, resolve),
    );
    peer.origin = 'https://peer.invalid:' + server.address().port;
    await verify(peer, { SSL_CERT_FILE: cert });
  } finally {
    if (server?.listening) {
      server.closeAllConnections();
      await new Promise((resolve) => server.close(resolve));
    }
    await rm(dir, { recursive: true, force: true });
  }
}
async function deviceCatalog({ post }) {
  for (const [id, name, report, fields] of [
    [
      'power.set',
      '设置通断',
      false,
      [{ key: 'on', type: 'boolean', label: '通电', required: true }],
    ],
    [
      'climate.report',
      '温湿度',
      true,
      [
        { key: 'temperature', label: '温度', unit: '°C', type: 'number', required: true },
        {
          key: 'humidity',
          label: '湿度',
          unit: '%',
          type: 'number',
          min: 0,
          max: 100,
          required: true,
        },
      ],
    ],
  ]) {
    await post('node-capabilities', {
      id,
      name,
      direction: report ? 'REPORT' : 'ACTION',
      adapter: report ? 'HTTPS' : 'GATEWAY',
      permission: report ? 'DEVICE' : 'OPERATOR',
      batch: !report,
      state: 'PUBLISHED',
      fields,
    });
    await post('node-types', {
      id: report ? 'sensor' : 'plug',
      name: report ? '温湿度计' : '智能插座',
      categoryId: 'iot',
      state: 'PUBLISHED',
      defaults: [{ id, version: 1 }],
      summary: report ? fields.map((f) => ({ id, key: f.key })) : [],
    });
  }
  return async (typeId, name) => post('nodes', { name, typeId, typeVersion: 1 });
}
module.exports = { withGateway, withPeer, deviceCatalog };
