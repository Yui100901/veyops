const assert = require('node:assert/strict');
const { execFileSync, spawn } = require('node:child_process');
const { randomUUID } = require('node:crypto');
const { readFileSync, realpathSync } = require('node:fs');
const { mkdir, writeFile } = require('node:fs/promises');
const { join } = require('node:path');

const metricFile = require.resolve('../../internal/control/linux_metrics.sh');
const metrics = readFileSync(metricFile, 'utf8');
const probeFile = require.resolve('../../internal/mountscan/scan.py');
const quote = (value) => "'" + value.replaceAll("'", "'\"'\"'") + "'";
const prefix = 'exec python3 -I -S -c ' + quote(readFileSync(probeFile, 'utf8')) + ' ';

// Pause the real walker at its first directory read until both independent workers advance.
const slowDirectory = `
import os, runpy, sys
script = sys.argv.pop(1)
original = os.scandir
def slow(fd):
    os.scandir = original
    os.write(3, b"R")
    if os.read(3, 1) != b"G": raise RuntimeError("scan cancelled")
    return original(fd)
os.scandir = slow
runpy.run_path(script, run_name="__main__")
`;
function monitorFixture(data) {
  const path = join(realpathSync(data), 'registered-directory');
  let barrier;
  function serve(command, accept) {
    if (command === metrics) {
      const channel = accept();
      channel.write(execFileSync('sh', [metricFile]));
      channel.exit(0);
      channel.end();
      return true;
    }
    if (!command.startsWith(prefix)) return false;
    const raw = command.slice(prefix.length);
    const input = JSON.parse(raw.slice(1, -1).replaceAll("'\"'\"'", "'"));
    assert.deepEqual(input.paths, [path]);
    const channel = accept();
    const child = spawn(
      'python3',
      ['-I', '-S', '-c', slowDirectory, probeFile, JSON.stringify(input)],
      {
        stdio: ['pipe', 'pipe', 'inherit', 'pipe'],
      },
    );
    child.stdin.end('null');
    child.stdout.pipe(channel, { end: false });
    child.stdio[3].once('data', () => {
      barrier = child.stdio[3];
    });
    child.once('close', (code) => {
      barrier = undefined;
      channel.exit(code ?? 1);
      channel.end();
    });
    channel.once('close', () => child.kill());
    return true;
  }
  async function verify({ db, server, taskId, request, eventually }) {
    const host = server.id;
    await mkdir(path);
    await writeFile(join(path, 'data'), Buffer.alloc(8192, 1));
    const root = await db
      .selectFrom('users')
      .select('id')
      .where('username', '=', 'root')
      .executeTakeFirstOrThrow();
    const project = randomUUID(),
      service = randomUUID();
    const times = { created_at: Date.now(), updated_at: Date.now() };
    await db
      .insertInto('projects')
      .values({
        id: project,
        name: 'Scan fixture',
        slug: 'scan-fixture',
        created_by: root.id,
        ...times,
      })
      .execute();
    await db
      .insertInto('services')
      .values({ id: service, project_id: project, name: 'Service', slug: 'fixture', ...times })
      .execute();
    await db
      .insertInto('artifacts')
      .values({
        id: randomUUID(),
        project_id: project,
        service_id: service,
        server_id: host,
        artifact_type: 'DIRECTORY',
        storage_type: 'SERVER_PATH',
        storage_key: path,
        artifact_name: 'Directory',
        created_at: Date.now(),
        physical_json: JSON.stringify({
          serverId: host,
          hostKeyFingerprint: server.host_key_fingerprint,
          location: 'SERVER_PATH',
          path,
        }),
      })
      .execute();
    await db.updateTable('monitor_settings').set({ enabled: 1 }).where('id', '=', 1).execute();
    const due = () =>
      db.updateTable('monitor_hosts').set({ next_at: 0 }).where('server_id', '=', host).execute();
    await db
      .insertInto('monitor_hosts')
      .values({ server_id: host, enabled: 1, next_at: 0, lease_until: 0, failures: 0 })
      .onConflict((oc) => oc.column('server_id').doUpdateSet({ enabled: 1, next_at: 0 }))
      .execute();
    const sample = () =>
      db
        .selectFrom('monitor_hosts')
        .select(['sampled_at', 'metrics_json'])
        .where('server_id', '=', host)
        .executeTakeFirstOrThrow();
    const first = await eventually(async () => {
      const s = await sample();
      return s.metrics_json && s;
    });
    const disk = JSON.parse(first.metrics_json)
      .disks.filter((d) => d.mountId && (d.mount === '/' || path.startsWith(d.mount + '/')))
      .sort((a, b) => b.mount.length - a.mount.length)[0];
    assert.ok(disk);
    const endpoint = '/monitoring/servers/' + host + '/capacity/directories';
    const response = request(endpoint, { mount: disk.mount });
    try {
      await eventually(() => barrier);
      assert.equal((await request(endpoint, { mount: disk.mount })).status, 503);
      const heartbeat = async () =>
        Number(
          (
            await db
              .selectFrom('tasks')
              .select('heartbeat_at')
              .where('id', '=', taskId)
              .where('status', '=', 'RUNNING')
              .executeTakeFirstOrThrow()
          ).heartbeat_at,
        );
      const before = await heartbeat();
      await due();
      await eventually(
        async () =>
          Number((await sample()).sampled_at) > Number(first.sampled_at) &&
          (await heartbeat()) > before,
      );
    } finally {
      barrier?.end('G');
    }
    const r = await response;
    const { data: report } = await r.json();
    assert.equal(r.status, 201);
    assert.equal(report.sampledAt, Number(first.sampled_at));
    assert.ok(report.observedAt >= report.sampledAt);
    assert.ok(report.items.some((item) => item.path === path && item.bytes >= 8192));
  }
  return { serve, verify };
}
module.exports = { monitorFixture };
