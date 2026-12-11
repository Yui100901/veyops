const assert = require('node:assert/strict');
const { execFileSync } = require('node:child_process');
const { randomBytes } = require('node:crypto');
const fs = require('node:fs/promises');
const { tmpdir } = require('node:os');
const { join } = require('node:path');

const key = (method, path) =>
  method + ' ' + path.replace(/\{[^}]+\}|:[\w]+/g, ':param').replace(/\/$/, '');

async function baselineOwnership(inventory, routes) {
  const owners = (await fs.readFile('tools/migration-baseline/write-owners.tsv', 'utf8'))
    .trimEnd()
    .split('\n')
    .slice(1)
    .map((line) => {
      const [owner, names, transition] = line.split('\t');
      return { owner, tables: names.split(' '), transition };
    });
  const byTable = new Map();
  for (const { owner, tables } of owners) {
    for (const table of tables) {
      assert.ok(!byTable.has(table), 'Multiple baseline owners for ' + table);
      byTable.set(table, owner);
    }
  }
  const domain = (source) => {
    const name = source.match(/\/modules\/([^/]+)\//)?.[1];
    assert.ok(name, 'Missing baseline module for ' + source);
    return name;
  };
  const modules = new Map();
  const get = (source) => {
    const name = domain(source);
    if (!modules.has(name))
      modules.set(name, { routes: [], writes: [], timers: [], taskHandlers: [] });
    return modules.get(name);
  };
  for (const r of routes) {
    if (r.baselineController)
      get(r.baselineController).routes.push({ method: r.method, path: r.path, entry: r.entry });
  }
  for (const [kind, first, second, operations] of inventory) {
    if (kind === 'table-write') {
      const owner = byTable.get(first);
      assert.ok(owner, 'Missing migration owner for table ' + first);
      get(second).writes.push({
        table: first,
        owner,
        source: second,
        operations: operations.split(','),
      });
    } else if (kind === 'timer') {
      get(first).timers.push({ source: first, method: second });
    } else if (kind === 'handler') {
      get(second).taskHandlers.push({ type: first, source: second });
    }
  }
  return {
    rollbackRevision: '4757176a9e33888eb86dceee6f0e86a2789b6f1f',
    tableOwners: owners,
    modules: Object.fromEntries([...modules].sort(([a], [b]) => a.localeCompare(b))),
    routesAddedAfterBaseline: routes
      .filter((r) => !r.baselineController)
      .map(({ method, path, entry }) => ({ method, path, entry })),
  };
}

async function main() {
  const output = process.argv[2];
  assert.ok(output && process.env.VEYOPS_BINARY, 'Pass an output path and set VEYOPS_BINARY');
  const native = JSON.parse(
    execFileSync(process.env.VEYOPS_BINARY, ['routes'], { encoding: 'utf8' }),
  );
  const binding = new Map(
    Object.entries(native).map(([entry, flags]) => {
      const [method, path] = entry.split(' ');
      return [key(method, path), { method, path, flags }];
    }),
  );
  const inventory = (await fs.readFile('tools/migration-baseline/inventory.tsv', 'utf8'))
    .trim()
    .split('\n')
    .map((row) => row.split('\t'));
  const baseline = new Map(
    inventory.filter(([type]) => type === 'route').map((row) => [key(row[1], row[2]), row]),
  );
  const dir = await fs.mkdtemp(join(tmpdir(), 'veyops-routes-'));
  let app;
  try {
    Object.assign(process.env, {
      DATABASE_CLIENT: 'sqlite',
      DATABASE_URL: '',
      DATA_DIR: dir,
      DATABASE_PATH: join(dir, 'app.db'),
      WORKER_ENABLED: 'false',
      ADMIN_PASSWORD: randomBytes(24).toString('hex'),
      ENCRYPTION_KEY: randomBytes(32).toString('hex'),
    });
    require('@nestjs/common').Logger.overrideLogger(false);
    app = await require('../../apps/api/dist/bootstrap').createApp();
    await app.init();
    const current = new Map();
    for (const layer of app.getHttpAdapter().getInstance().router.stack) {
      if (!layer.route) continue;
      for (const verb of Object.keys(layer.route.methods)) {
        const method = verb.toUpperCase(),
          path = layer.route.path;
        if (path.startsWith('/api/v1/')) current.set(key(method, path), { method, path });
      }
    }
    const all = [...new Set([...baseline.keys(), ...binding.keys(), ...current.keys()])].sort();
    const routes = all.map((id) => {
      const frozen = baseline.get(id),
        go = binding.get(id),
        ts = current.get(id);
      const [method, path] = ts
        ? [ts.method, ts.path]
        : go
          ? [go.method, go.path]
          : [frozen[1], frozen[2]];
      return {
        method,
        path,
        baselineController: frozen?.[6] ?? null,
        nest: Boolean(ts),
        go: go?.flags ?? [],
        entry: go ? 'go-registered' : ts ? 'nest-upstream' : 'retired',
      };
    });
    const {
      TaskHandlerRegistry,
    } = require('../../apps/api/dist/modules/tasks/task-handler.registry');
    const registry = app.get(TaskHandlerRegistry);
    const counts = Object.fromEntries(
      ['go-registered', 'nest-upstream', 'retired'].map((label) => [
        label,
        routes.filter((r) => r.entry === label).length,
      ]),
    );
    assert.ok(
      routes.some(
        (r) =>
          r.method === 'GET' &&
          r.path === '/api/v1/auth/me' &&
          r.go.includes('GO_CONTROL_MODULES=auth'),
      ),
    );
    assert.ok(current.size > 0 && baseline.size > 0);
    const report = {
      revision: execFileSync('git', ['rev-parse', 'HEAD'], { encoding: 'utf8' }).trim(),
      counts,
      baselineOwnership: await baselineOwnership(inventory, routes),
      routes,
      nestTaskHandlers: [...registry.handlers.keys()].sort(),
      moduleFixtures: require('../migration-baseline/modules.json'),
    };
    await fs.writeFile(output, JSON.stringify(report, null, 2) + '\n');
    console.log(
      JSON.stringify(counts),
      current.size + ' current Nest routes',
      Object.keys(report.moduleFixtures).length + ' baseline modules',
    );
  } finally {
    try {
      await app?.close();
    } finally {
      await fs.rm(dir, { recursive: true, force: true });
    }
  }
}
main().catch((e) => {
  console.error(e);
  process.exitCode = 1;
});
