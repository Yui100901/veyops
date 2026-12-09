// Build the API first. Pass --baseline <built worktree> to measure the old global endpoint.
const assert = require('node:assert/strict');
const { mkdtempSync, rmSync } = require('node:fs');
const { tmpdir } = require('node:os');
const path = require('node:path');
const { createRequire } = require('node:module');
const { performance } = require('node:perf_hooks');

const baseline = process.argv[2] === '--baseline';
const apiRoot = baseline ? path.resolve(process.argv[3]) : path.resolve(__dirname, '../..');
const fromRepo = createRequire(path.join(apiRoot, 'package.json'));
fromRepo('reflect-metadata');
const SQLite = fromRepo('better-sqlite3');
const { Kysely, SqliteDialect } = fromRepo('kysely');
const dist = (name) => fromRepo('./apps/api/dist/' + name);
const { DatabaseService } = dist('core/database/database.service');
const { GraphFlowCatalogController } = dist(
  'modules/execution-graphs/graph-flow-catalog.controller',
);
const { PortalService } = dist('modules/portal/portal.module');
const { compileCanvas } = dist('modules/execution-graphs/execution-graph-canvas');
const { expandGraphTemplate } = dist('modules/execution-graphs/graph-flow-templates');

const time = Date.UTC(2026, 0, 1);
const samples = 21;
const uuid = (group, n) => group + '0000000-0000-4000-8000-' + String(n).padStart(12, '0');
const actor = uuid('1', 1);

function populate(sqlite, count) {
  function insert(table, columns) {
    const placeholders = columns
      .split(',')
      .map(() => '?')
      .join(',');
    return sqlite.prepare(`insert into ${table} (${columns}) values (${placeholders})`);
  }
  const user = insert('users', 'id,username,password_hash,created_at,updated_at');
  const server = insert('servers', 'id,name,host,username,is_active,created_at,updated_at');
  const serverIds = [null, uuid('8', 1), uuid('8', 2)];
  const project = insert('projects', 'id,name,slug,created_by,created_at,updated_at');
  const svc = insert('services', 'id,project_id,name,slug,runtime_name,created_at,updated_at');
  const address = insert('service_addresses', 'id,service_id,name,url,position');
  const graph = insert(
    'execution_graphs',
    'id,project_id,published_version,revision,draft_json,created_at,updated_at',
  );
  const version = insert(
    'execution_graph_versions',
    'id,graph_id,version,source_revision,definition_json,created_at,created_by',
  );
  const run = insert(
    'execution_flow_runs',
    'id,project_id,graph_id,version,flow_id,flow_name,created_by,idempotency_key,request_hash,configuration_hash,inputs_json,status,created_at,finished_at,execution_server_id',
  );
  const node = insert(
    'execution_node_runs',
    'id,run_id,node_id,name,node_type,position,status,log',
  );
  const projects = [];
  sqlite.transaction(() => {
    user.run(actor, 'bench', 'unused', time, time);
    server.run(serverIds[1], 'active', 'active.example.invalid', 'user', 1, time, time);
    server.run(serverIds[2], 'retired', 'retired.example.invalid', 'user', 0, time, time);
    for (let p = 0; p < count; p++) {
      const id = uuid('2', p);
      const key = 'project-' + String(p).padStart(3, '0');
      project.run(id, key, key, actor, time, time);
      const serviceIds = [];
      for (let s = 0; s < 4; s++) {
        const sid = uuid('3', p * 4 + s);
        serviceIds.push(sid);
        svc.run(sid, id, 'service-' + s, 's' + s, key + '-s' + s, time, time);
        for (let a = 0; a < 2; a++)
          address.run(
            uuid('4', p * 8 + s * 2 + a),
            sid,
            'url-' + a,
            'https://example.invalid/' + key + '/' + s + '/' + a,
            a,
          );
      }
      const { canvas } = expandGraphTemplate('MINIMAL_CI_CD', 'DIRECTORY', 'FLOW_V2');
      for (const n of canvas.nodes)
        if (n.type === 'START') n.start.release = { serviceId: serviceIds[0] };
      const definition = compileCanvas(canvas, false);
      assert.equal(definition.flows.length, 3);
      const json = JSON.stringify(definition);
      graph.run(id, id, 1, 1, json, time, time);
      version.run(uuid('5', p), id, 1, 1, json, time, actor);
      projects.push({ id, flows: definition.flows, serviceIds });
    }
  })();
  let inserted = 0;
  const fill = sqlite.transaction((total) => {
    while (inserted < total) {
      const n = inserted++;
      const p = projects[n % count];
      const round = Math.floor(n / count);
      const flow = p.flows[round % 3];
      const id = uuid('6', n);
      const isRelease = round % 3 === 2;
      const inputs = isRelease
        ? { simplified: { serviceId: p.serviceIds[Math.floor(round / 3) % 4] } }
        : {};
      run.run(
        id,
        p.id,
        p.id,
        1,
        flow.id,
        flow.name,
        actor,
        id,
        id,
        id,
        JSON.stringify(inputs),
        'SUCCESS',
        time + n,
        time + n,
        isRelease ? serverIds[Math.floor(round / 12) % serverIds.length] : null,
      );
      if (isRelease) node.run(uuid('7', n), id, 'deploy', '部署', 'SHELL', 0, 'SUCCESS', '');
    }
  });
  return { projects, fill };
}

// Compare a visible card with a separate direct history query, including platform and retired targets.
function checkAttempts(sqlite, project) {
  const expected = sqlite.prepare(`
    select id from (
      select id, row_number() over (partition by execution_server_id order by created_at desc, id desc) as rank
      from execution_flow_runs
      where project_id = ? and json_extract(inputs_json, '$.simplified.serviceId') = ?
        and deleted_at is null
        and exists (select 1 from execution_node_runs where run_id = execution_flow_runs.id and node_type = 'SHELL')
    ) where rank = 1 order by id`);
  for (const service of project.services) {
    const ids = expected.all(project.id, service.id).map((r) => r.id);
    assert.deepEqual(service.flowAttempts.map((a) => a.id).sort(), ids);
  }
}

async function measure(read, expectedCount) {
  for (let i = 0; i < 3; i++) await read();
  const times = [];
  let result;
  for (let i = 0; i < samples; i++) {
    const start = performance.now();
    result = await read();
    times.push(performance.now() - start);
  }
  assert.equal(Array.isArray(result) ? result.length : result.projects.length, expectedCount);
  times.sort((a, b) => a - b);
  const quantile = (q) => Number(times[Math.ceil(times.length * q) - 1].toFixed(2));
  return {
    p50: quantile(0.5),
    p95: quantile(0.95),
    bytes: Buffer.byteLength(JSON.stringify({ data: result })),
  };
}

async function runCase(count) {
  const dir = mkdtempSync(path.join(tmpdir(), 'veyops-project-catalog-'));
  process.env.DATABASE_CLIENT = 'sqlite';
  process.env.DATABASE_PATH = path.join(dir, 'catalog.sqlite');
  let db;
  try {
    const migration = new DatabaseService();
    try {
      await migration.onModuleInit();
    } finally {
      await migration.onApplicationShutdown();
    }
    const sqlite = new SQLite(process.env.DATABASE_PATH);
    sqlite.pragma('journal_mode = WAL');
    sqlite.pragma('foreign_keys = ON');
    sqlite.pragma('synchronous = NORMAL');
    let trace;
    db = new Kysely({
      dialect: new SqliteDialect({ database: sqlite }),
      log(event) {
        if (trace && event.level === 'query') trace.push(event.query);
      },
    });
    async function explainHistory(endpoint, read) {
      trace = [];
      await read();
      const queries = trace.filter(({ sql }) => /execution_flow_runs/.test(sql));
      trace = undefined;
      assert.ok(queries.length, 'Expected an execution history query for ' + endpoint);
      for (const { sql, parameters } of queries) {
        const plan = sqlite
          .prepare('explain query plan ' + sql)
          .all(...parameters)
          .map((p) => p.detail);
        console.log(JSON.stringify({ endpoint, plan }));
        if (endpoint === 'page') {
          const seeks = plan.filter((detail) =>
            detail.includes('execution_flow_runs_service_host_latest'),
          );
          assert.ok(
            seeks.some((detail) => detail.includes('project_id=? AND <expr>=? AND <expr>>?')),
            'Expected an indexed seek to the next target',
          );
          assert.ok(
            seeks.some((detail) => detail.includes('project_id=? AND <expr>=? AND <expr>=?')),
            'Expected an indexed lookup of the target’s latest release',
          );
        }
        if (endpoint === 'summariesAfterDelete') {
          assert.ok(
            plan.some((detail) =>
              /SEARCH run USING INDEX .*project_id=\? AND flow_id=\?/.test(detail),
            ),
          );
          assert.ok(
            !plan.some((detail) => /SCAN (run|latest)\b|USE TEMP B-TREE FOR ORDER BY/.test(detail)),
          );
        }
      }
    }
    const database = { client: 'sqlite', db };
    const { projects, fill } = populate(sqlite, count);
    const portal = new PortalService(database);
    const flows = new GraphFlowCatalogController(database);
    const page = () => portal.list({ page: 1, pageSize: 10 });
    for (const history of baseline ? [100000] : [10000, 50000, 100000]) {
      fill(history);
      sqlite.exec('analyze');
      if (baseline) {
        console.log(
          JSON.stringify({
            count,
            history,
            global: await measure(() => flows.list(), count),
            globalPage: await measure(() => portal.list({}), count),
          }),
        );
        await explainHistory('oldGlobalSummaries', () => flows.list());
        continue;
      }
      const cards = await page();
      const visible = cards.projects.map((p) => p.id);
      checkAttempts(sqlite, cards.projects[0]);
      assert.equal(visible.length, 10);
      const summaries = (ids) => flows.list(undefined, ids.join(','));
      const row = {
        count,
        history,
        page: await measure(page, 10),
        filteredPage: await measure(
          () => portal.list({ page: 1, pageSize: 10, projectId: visible[0] }),
          1,
        ),
        ten: await measure(() => summaries(visible), 10),
        one: await measure(() => summaries(visible.slice(0, 1)), 1),
      };
      console.log(JSON.stringify(row));
      if (count !== 500 || history !== 100000) continue;
      const projectId = projects[0].id;
      const readSingle = () => summaries([projectId]);
      const release = projects[0].flows[2];
      const before = (await readSingle())[0].flows.find((f) => f.id === release.id);
      const previous = sqlite
        .prepare(
          'select id from execution_flow_runs where project_id = ? and flow_id = ? order by created_at desc, id desc limit 2',
        )
        .all(projectId, before.id);
      assert.equal(previous[0].id, before.latestRun.id);
      sqlite
        .prepare('update execution_flow_runs set deleted_at = ? where id = ?')
        .run(time + history, before.latestRun.id);
      const after = (await readSingle())[0].flows.find((f) => f.id === before.id);
      assert.equal(after.latestRun.id, previous[1].id);
      checkAttempts(
        sqlite,
        (await page()).projects.find((p) => p.id === projectId),
      );
      await explainHistory('page', page);
      await explainHistory('summariesAfterDelete', readSingle);
    }
  } finally {
    try {
      if (db) await db.destroy();
    } finally {
      rmSync(dir, { recursive: true, force: true });
    }
  }
}

(async () => {
  const sqlite = new SQLite(':memory:');
  console.log(
    JSON.stringify({
      node: process.version,
      sqlite: sqlite.prepare('select sqlite_version() as version').get().version,
      samples,
      warmups: 3,
      baseline,
    }),
  );
  sqlite.close();
  for (const count of baseline ? [500] : [10, 100, 500]) await runCase(count);
})().catch((error) => {
  console.error(error);
  process.exitCode = 1;
});
