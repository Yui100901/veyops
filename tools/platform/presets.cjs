const assert = require('node:assert/strict');
const { readFile, readdir, readlink, writeFile } = require('node:fs/promises');
const { join } = require('node:path');
const { fixture } = require('./fixture.cjs');

const targets = {
  delivery: ['delivery', 'projects', 'flows', 'nodes', 'servers', 'operations'],
  operations: ['operations', 'servers', 'monitor', 'containers'],
  monitor: ['servers', 'monitor', 'logs', 'notifications'],
  iot: ['actions', 'telemetry', 'events', 'https', 'mqtt', 'wss', 'flows'],
  full: ['monitor', 'ai', 'delivery', 'containers', 'operations', 'mqtt', 'wss'],
};
const endpoints = {
  projects: 'projects',
  servers: 'servers',
  monitor: 'service-monitors',
  operations: 'operation-schedules',
  delivery: 'git-sources',
  mqtt: 'node-mqtt',
  wss: 'node-wss',
  ai: 'ai/providers',
  notifications: 'notifications',
};

async function inspectHost(child, origin, driver) {
  if (process.platform !== 'linux') return;
  const base = '/proc/' + child.pid;
  const owned = new Set();
  for (const fd of await readdir(base + '/fd')) {
    const link = await readlink(base + '/fd/' + fd).catch(() => '');
    const socket = /^socket:\[(\d+)\]$/.exec(link);
    if (socket) owned.add(socket[1]);
  }
  const port = new URL(origin).port;
  const allowed = new Set([Number(port)]);
  if (driver === 'postgres')
    allowed.add(Number(new URL(process.env.VEYOPS_TEST_POSTGRES_URL).port || 5432));
  const listeners = [];
  for (const net of ['tcp', 'tcp6']) {
    const raw = await readFile(base + '/net/' + net, 'utf8');
    for (const line of raw.trim().split('\n').slice(1)) {
      const row = line.trim().split(/\s+/);
      if (!owned.has(row[9])) continue;
      const local = parseInt(row[1].split(':')[1], 16);
      const remote = parseInt(row[2].split(':')[1], 16);
      if (row[3] === '0A') listeners.push(local);
      else
        assert.ok(
          local === Number(port) || allowed.has(remote),
          'unexpected outbound TCP connection',
        );
    }
  }
  assert.deepEqual(listeners, [Number(port)]);
  for (const tid of await readdir(base + '/task')) {
    const children = await readFile(base + '/task/' + tid + '/children', 'utf8').catch(() => '');
    assert.equal(children.trim(), '', 'unexpected child process');
  }
}

async function check(driver, preset) {
  await fixture(driver, async ({ root, cli, serve }) => {
    const plan = (...args) => JSON.parse(cli(['modules', ...args]));
    const options = ['--preset', preset];
    const trial = plan('plan', ...options);
    const installed = plan('install', ...options);
    assert.ok(installed.created);
    assert.deepEqual(trial.enabled, installed.enabled);
    assert.deepEqual(installed.installed, installed.enabled);
    for (const item of targets[preset])
      assert.ok(installed.enabled.includes(item), item + ' should be enabled');
    assert.equal(plan('install', '--preset', 'full').created, false);
    assert.deepEqual(plan('check').enabled, trial.enabled);
    cli('check-standalone');
    await serve(
      {
        VEYOPS_AI_AGENT_ENABLED: 'false',
        ...(!installed.enabled.includes('wss') && { VEYOPS_WSS_ADDR: 'not-an-address' }),
      },
      async ({ get, call, origin, child }) => {
        const live = await get('modules');
        for (const key of ['enabled', 'installed', 'timers', 'taskTypes', 'subscriptions'])
          assert.deepEqual(live[key], installed[key], key);
        const health = await (await fetch(origin + '/readyz/modules')).json();
        assert.equal(health.ready, true);
        assert.equal(health.enabled, installed.enabled.length);
        assert.equal(health.timers, installed.timers.length);
        for (const [key, path] of Object.entries(endpoints))
          await call('GET', path, null, live.enabled.includes(key) ? 200 : 404);
        for (const id of ['mqtt', 'wss', 'ai'])
          assert.equal(
            live.availability[id].state,
            live.enabled.includes(id) ? 'UNCONFIGURED' : 'NOT_INSTALLED',
          );
        if (preset === 'monitor') {
          assert.ok(!live.timers.some((t) => /Graph|Address|Flow|External|Discover/.test(t)));
          assert.deepEqual(live.taskTypes, []);
        }
        if (preset === 'iot')
          assert.ok(
            !live.installed.some((m) =>
              ['delivery', 'servers', 'operations', 'containers'].includes(m),
            ),
          );
        if (preset === 'operations') assert.ok(!live.installed.includes('projects'));
        if (preset === 'full')
          assert.equal(live.installed.length, Object.keys(live.availability).length);
        await inspectHost(child, origin, driver);
      },
    );
    if (preset === 'full') {
      const path = join(root, 'modules.json');
      const config = JSON.parse(await readFile(path, 'utf8'));
      config.enable = ['monitor', 'logs', 'notifications'];
      await writeFile(path, JSON.stringify(config));
      const old = plan('install', '--preset', 'iot');
      assert.ok(
        !old.created && old.installed.includes('delivery') && !old.enabled.includes('delivery'),
      );
      assert.deepEqual(JSON.parse(await readFile(path, 'utf8')), config);
      await serve({ VEYOPS_WSS_ADDR: 'not-a-listener' }, async ({ get, call, child, origin }) => {
        const live = await get('modules');
        assert.equal(live.availability.delivery.state, 'DISABLED');
        assert.equal(live.availability.mqtt.state, 'DISABLED');
        await call('GET', 'node-mqtt', null, 404);
        await call('POST', 'commands/execute', {}, 404);
        await call('GET', 'projects', null, 404);
        await get('service-monitors');
        await inspectHost(child, origin, driver);
      });
      await writeFile(path, JSON.stringify({ ...config, install: ['monitor'], enable: ['mqtt'] }));
      cli(['serve', '--standalone'], {}, /mqtt.*未安装/);
      await writeFile(path, '{"version":1,"install":[');
      cli(['serve', '--standalone'], {}, /清单/);
      cli(['modules', 'install', '--preset', 'full'], {}, /清单/);
      assert.equal(await readFile(path, 'utf8'), '{"version":1,"install":[');
    }
    console.log(
      'PASS',
      driver,
      preset,
      installed.enabled.length,
      'modules,',
      installed.timers.length,
      'timers, health, routing, isolation',
    );
  });
}

(async () => {
  for (const driver of ['sqlite', 'postgres'])
    for (const preset of Object.keys(targets)) await check(driver, preset);
})().catch((e) => {
  console.error(e);
  process.exitCode = 1;
});
