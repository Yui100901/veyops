const { spawn, execFileSync } = require('node:child_process');
const { createInterface } = require('node:readline');
const { randomBytes } = require('node:crypto');
const { join, dirname } = require('node:path');
const { once } = require('node:events');
const { eventually } = require('./fixture.cjs');
const { withPeer } = require('../node-management/gateway-fixture.cjs');

async function processHost(binary, env, hosts) {
  const child = spawn(binary, [], {
    env: { ...process.env, ...env },
    stdio: ['pipe', 'pipe', 'inherit'],
  });
  const inbox = [];
  createInterface({ input: child.stdout }).on('line', (s) => inbox.push(JSON.parse(s)));
  const read = (key) =>
    eventually(() => {
      const index = inbox.findIndex((o) => Object.hasOwn(o, key));
      if (index >= 0) return inbox.splice(index, 1)[0];
      if (child.exitCode != null) throw Error('MQTT lab exited ' + child.exitCode);
    });
  let closed = false;
  const close = async () => {
    if (closed || child.exitCode != null) return;
    closed = true;
    const done = once(child, 'exit');
    const timer = setTimeout(() => child.kill(), 3000);
    try {
      child.stdin.end();
      await done;
    } finally {
      clearTimeout(timer);
    }
  };
  hosts.add(close);
  const ready = await read('ready');
  return {
    ready,
    close,
    inbox,
    read,
    async send(obj) {
      child.stdin.write(JSON.stringify(obj) + '\n');
      return (await read('ok')).ok;
    },
  };
}
async function lab(root, config, work) {
  return withPeer(async (peer, trust) => {
    const { address } = peer;
    const bin = process.env.MQTT_LAB || join(root, 'mqttlab');
    if (!process.env.MQTT_LAB) execFileSync('go', ['build', '-o', bin, './tools/platform/mqttlab']);
    const hosts = new Set();
    const env = {
      ...trust,
      LAB_CERT: trust.SSL_CERT_FILE,
      LAB_KEY: join(dirname(trust.SSL_CERT_FILE), 'key.pem'),
      LAB_ADDRESS: address + ':0',
      LAB_HOST: 'peer.invalid',
      LAB_CONFIG: JSON.stringify(config),
    };
    for (const k of ['platform', 'lamp-a', 'lamp-b', 'sensor-a', 'sensor-b'])
      env['LAB_' + k] = randomBytes(20).toString('hex');
    const run = (opts) => processHost(bin, opts, hosts);
    const start = async () => {
      const b = await run(env);
      env.LAB_ADDRESS = b.ready.address;
      return b;
    };
    const topic = (external, kind) =>
      (config.prefix || 'veyops/v1') +
      '/' +
      external +
      '/' +
      (config.topics?.[kind] || kind.toLowerCase());
    const origin = () =>
      (config.transport === 'WSS' ? 'wss' : 'mqtts') +
      '://peer.invalid:' +
      env.LAB_ADDRESS.split(':')[1];
    const open = async (external) => {
      const d = await run({
        ...trust,
        LAB_HOST: env.LAB_HOST,
        LAB_ADDRESS: env.LAB_ADDRESS,
        LAB_STORE: join(root, external + '.jsonl'),
        LAB_CONFIG: JSON.stringify({ ...config, origin: origin(), username: external }),
        LAB_PASSWORD: env['LAB_' + external],
      });
      return {
        ...d,
        publish: (body, id = external, retain = false) =>
          d.send({ topic: topic(id, body.type), body, retain }),
        command: () => d.read('command'),
      };
    };
    try {
      const broker = await start();
      await work({
        broker,
        peer,
        start,
        open,
        topic,
        trust,
        address,
        secret: env.LAB_platform,
        config: { ...config, address, origin: origin(), username: 'platform' },
      });
    } finally {
      await Promise.all([...hosts].map((f) => f()));
    }
  });
}
module.exports = { lab };
