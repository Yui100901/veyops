import { get as httpGet } from 'node:http';
import { readBytes } from '../infrastructure/docker/engine';
import 'reflect-metadata';
import assert from 'node:assert/strict';
import { execFile } from 'node:child_process';
import { randomUUID } from 'node:crypto';
import { link, lstat, mkdir, mkdtemp, readFile, rm, symlink, writeFile } from 'node:fs/promises';
import { createServer } from 'node:http';
import type { AddressInfo } from 'node:net';
import { join } from 'node:path';
import test from 'node:test';
import { promisify } from 'node:util';
import { DatabaseService } from '../core/database/database.service';
import type { AuditService } from '../modules/audit/audit.service';
import type { SshService, SshTarget } from '../infrastructure/ssh/ssh.service';
import { ArtifactCleanupService } from '../modules/artifacts/artifact-cleanup.service';
import {
  physicalKey,
  type ArtifactPhysical,
  type ArtifactPhysicalService,
} from '../modules/artifacts/artifact-physical.service';
import { MountAttributionService } from '../modules/monitoring/mount-attribution.service';
import type { ServersService } from '../modules/servers/servers.service';
import { createPostgresTestDatabase, postgresTestUrl } from './helpers/isolated-postgres';

const run = promisify(execFile);
const imageIds = ['a', 'b'].map((id) => 'sha256:' + id.repeat(64));
const bytes = async (path: string) => (await lstat(path)).blocks * 512;

for (const postgres of [false, true]) {
  test(
    (postgres ? 'PostgreSQL' : 'SQLite') +
      ' attributes registered Linux objects and shared Docker layers once without modifying them',
    { skip: process.platform !== 'linux' || (postgres && !postgresTestUrl) },
    async (t) => {
      const dir = await mkdtemp('/tmp/veyops-disk-');
      t.after(() => rm(dir, { recursive: true, force: true }));
      const data = Buffer.alloc(16_384, 123);
      const workspace = join(dir, 'build'),
        nested = join(workspace, 'result'),
        managed = join(dir, 'standalone');
      const sharedFile = join(nested, 'shared-file'),
        alias = join(workspace, 'alias');
      const dockerRoot = join(dir, 'engine');
      const layers = ['first', 'second', 'common'].map((id) =>
        join(dockerRoot, 'overlay2', id, 'diff'),
      );
      await mkdir(nested, { recursive: true });
      for (const path of layers) {
        await mkdir(path, { recursive: true });
        await writeFile(join(path, 'content'), data);
      }
      await writeFile(sharedFile, data);
      await writeFile(managed, data);
      await link(sharedFile, alias);
      const external = join(dir, 'unregistered');
      await writeFile(external, Buffer.alloc(128 * 1024));
      await symlink(external, join(workspace, 'pointer'));

      const requests: string[] = [];
      let blocked = false;
      let unreadableImage: string | undefined;
      const socket = join(dir, 'docker.sock');
      const docker = createServer((req, res) => {
        const path = decodeURIComponent(req.url!);
        requests.push(req.method + ' ' + path);
        let body: unknown;
        if (blocked || path === '/images/' + unreadableImage + '/json') res.statusCode = 403;
        else if (path === '/info') body = { DockerRootDir: dockerRoot, Driver: 'overlay2' };
        else if (path === '/images/json?all=1')
          body = imageIds.map((Id, i) => ({ Id, RepoTags: ['demo:' + i], Size: 100_000_000 }));
        else {
          const index = imageIds.findIndex((id) => path === '/images/' + id + '/json');
          if (index >= 0)
            body = {
              Id: imageIds[index],
              GraphDriver: {
                Name: 'overlay2',
                Data: { UpperDir: layers[index], LowerDir: layers[2] },
              },
            };
          else res.statusCode = 404;
        }
        res.end(JSON.stringify(body ?? {}));
      });
      let tcpPort: number | undefined;
      try {
        await new Promise<void>((resolve, reject) =>
          docker.once('error', reject).listen(socket, resolve),
        );
      } catch (error) {
        // Some CI environments allow isolated loopback HTTP but disallow Unix socket listeners.
        if ((error as NodeJS.ErrnoException).code !== 'EPERM') throw error;
        await new Promise<void>((resolve, reject) =>
          docker.once('error', reject).listen(0, '127.0.0.1', resolve),
        );
        tcpPort = (docker.address() as AddressInfo).port;
      }
      t.after(() => new Promise<void>((resolve) => docker.close(() => resolve())));

      const mounts = (await readFile('/proc/self/mountinfo', 'utf8'))
        .trim()
        .split('\n')
        .map((line) => {
          const fields = line.split(' ');
          return {
            mount: fields[4],
            mountId: fields[0],
            deviceId: fields[2],
            fs: line.split(' - ')[1].split(' ')[0],
          };
        });
      const disk = mounts
        .filter(({ mount }) => mount === '/' || dir.startsWith(mount + '/'))
        .sort(
          (a, b) => b.mount.length - a.mount.length || Number(b.mountId) - Number(a.mountId),
        )[0];
      const boot = (await readFile('/proc/sys/kernel/random/boot_id', 'utf8')).trim();
      process.env.DATABASE_CLIENT = 'sqlite';
      process.env.DATABASE_PATH = ':memory:';
      const store = postgres ? await createPostgresTestDatabase(t) : new DatabaseService();
      if (!postgres) {
        await store.onModuleInit();
        t.after(() => store.onApplicationShutdown());
      }
      const db = store.db;
      const now = Date.now(),
        times = { created_at: now, updated_at: now };
      const project = randomUUID(),
        service = randomUUID(),
        user = randomUUID();
      const server = randomUUID(),
        graph = randomUUID(),
        flow = randomUUID(),
        fp = 'fingerprint';
      await db
        .insertInto('users')
        .values({ id: user, username: 'operator', password_hash: 'unused', ...times })
        .execute();
      await db
        .insertInto('servers')
        .values({ id: server, name: 'fixture', host: 'fixture', username: 'ops', ...times })
        .execute();
      await db
        .insertInto('projects')
        .values({ id: project, name: 'fixture', slug: 'fixture', created_by: user, ...times })
        .execute();
      await db
        .insertInto('services')
        .values({ id: service, project_id: project, name: 'web', slug: 'web', ...times })
        .execute();
      await db
        .insertInto('execution_graphs')
        .values({ id: graph, project_id: project, revision: 1, draft_json: '{}', ...times })
        .execute();
      await db
        .insertInto('execution_graph_versions')
        .values({
          id: randomUUID(),
          graph_id: graph,
          version: 1,
          source_revision: 1,
          definition_json: '{}',
          created_by: user,
          created_at: now,
        })
        .execute();
      await db
        .insertInto('execution_flow_runs')
        .values({
          id: flow,
          project_id: project,
          graph_id: graph,
          version: 1,
          flow_id: 'start',
          flow_name: 'build',
          created_by: user,
          idempotency_key: flow,
          request_hash: flow,
          configuration_hash: flow,
          inputs_json: JSON.stringify({
            simplified: { placement: { target: { hostKeyFingerprint: fp } } },
          }),
          workspace_path: workspace,
          execution_server_id: server,
          created_at: now,
          status: 'SUCCEEDED',
        })
        .execute();
      await db
        .insertInto('monitor_hosts')
        .values({
          server_id: server,
          enabled: 1,
          interface_name: null,
          next_at: now,
          lease: null,
          lease_until: 0,
          failures: 0,
          attempt_at: now,
          sampled_at: now,
          error: null,
          raw_json: JSON.stringify({ boot }),
          metrics_json: JSON.stringify({ disks: [disk] }),
        })
        .execute();
      const put = async (
        path: string,
        kind: 'FILE' | 'DIRECTORY',
        label: string,
        fingerprint = fp,
      ) => {
        const id = randomUUID();
        const physical: ArtifactPhysical = {
          serverId: server,
          location: 'SERVER_PATH',
          owner: 'MANAGED',
          kind,
          path,
          sizeBytes: data.length,
          hostKeyFingerprint: fingerprint,
        };
        await db
          .insertInto('artifacts')
          .values({
            id,
            project_id: project,
            service_id: service,
            server_id: server,
            artifact_type: kind,
            storage_type: 'SERVER_PATH',
            storage_key: path,
            physical_json: JSON.stringify(physical),
            physical_key: physicalKey(physical),
            artifact_name: label,
            created_at: now,
          })
          .execute();
        return id;
      };
      await put(workspace, 'DIRECTORY', 'release 1');
      await put(workspace + '/', 'DIRECTORY', 'release 2');
      await put(nested, 'DIRECTORY', 'inner');
      await put(external, 'FILE', 'other-host', 'changed');
      const standalone = await put(managed, 'FILE', 'eligible');
      const appliance = {
        id: server,
        host: 'fixture',
        port: 22,
        credentialId: 'test',
        username: 'ops',
        hostKeyFingerprint: fp,
      };
      let possibleReflinks = false;
      let calls = 0,
        offline = false,
        verified = 0;
      const physical = {
        verify: async () => {
          verified++;
          return { status: 'AVAILABLE' };
        },
      } as unknown as ArtifactPhysicalService;
      const inventory = new MountAttributionService(
        store,
        { sshTarget: async () => appliance } as unknown as ServersService,
        {
          withDocker: async (
            _target: unknown,
            _options: unknown,
            run: (engine: unknown) => Promise<unknown>,
          ) =>
            run({
              json: (path: string) =>
                new Promise((resolve, reject) => {
                  const req = httpGet(
                    tcpPort
                      ? { host: '127.0.0.1', port: tcpPort, path }
                      : { socketPath: socket, path },
                    (res) => {
                      if (res.statusCode !== 200) {
                        res.resume();
                        reject(Error('unavailable'));
                        return;
                      }
                      void readBytes(res)
                        .then((bytes) => resolve(JSON.parse(bytes.toString())))
                        .catch(reject);
                    },
                  );
                  req.on('error', reject);
                }),
            }),
          execute: async (_target: SshTarget, cmd: string, options: { stdin: string }) => {
            calls++;
            if (offline) throw new Error('offline');
            const proc = run('/bin/sh', ['-c', cmd], { timeout: 18000 });
            proc.child.stdin!.end(options.stdin);
            const { stdout } = await proc;
            if (possibleReflinks)
              return {
                exitCode: 0,
                stdout: JSON.stringify({ ...JSON.parse(stdout), possibleReflinks: true }),
              };
            return { exitCode: 0, stdout };
          },
        } as unknown as SshService,
        new ArtifactCleanupService(store, {} as AuditService, physical),
        physical,
      );
      await assert.rejects(inventory.inspect(server, external), /挂载点/);
      const [report, again] = await Promise.all([
        inventory.inspect(server, disk.mount),
        inventory.inspect(server, disk.mount),
      ]);
      assert.deepEqual(report, again);
      assert.equal(calls, 1);
      const work = report.items.find((item) => item.path === workspace)!;
      assert.equal(work.links.length, 3);
      assert.equal(work.kind, 'WORKSPACE');
      assert.equal(
        work.bytes,
        (await bytes(workspace)) + (await bytes(join(workspace, 'pointer'))),
      );
      assert.equal(
        report.items.find((item) => item.path === nested)?.bytes,
        (await bytes(nested)) + (await bytes(sharedFile)),
      );
      assert.equal(
        report.items.some((item) => item.path === external),
        false,
      );
      const [first, second, shared] = await Promise.all(
        layers.map(async (path) => (await bytes(path)) + (await bytes(join(path, 'content')))),
      );
      assert.equal(report.docker.images.length, 2);
      assert.equal(report.docker.sharedBytes, shared);
      assert.deepEqual(
        report.items
          .filter(({ kind }) => kind === 'IMAGE')
          .map(({ bytes }) => bytes)
          .sort(),
        [first, second].sort(),
      );
      const sum =
        work.bytes! +
        (await bytes(nested)) +
        (await bytes(sharedFile)) +
        (await bytes(managed)) +
        first +
        second +
        shared;
      assert.equal(report.attributedBytes, sum);
      if (report.unattributedBytes !== null)
        assert.equal(report.unattributedBytes, report.usedBytes! - sum);
      if (['tmpfs', 'ext2', 'ext3', 'ext4'].includes(disk.fs)) {
        assert.equal(report.verifiedReclaimableBytes, await bytes(managed));
        assert.equal(verified, 1);
      }
      possibleReflinks = true;
      const reflink = await inventory.inspect(server, disk.mount);
      assert.equal(reflink.verifiedReclaimableBytes, null);
      assert.equal(reflink.unattributedBytes, null);
      possibleReflinks = false;
      // The second image still owns the common layer when its inspect request fails.
      unreadableImage = imageIds[1];
      const incomplete = await inventory.inspect(server, disk.mount);
      assert.equal(incomplete.status, 'PARTIAL');
      assert.equal(incomplete.items.filter((item) => item.kind === 'IMAGE').length, 0);
      assert.equal(incomplete.docker.sharedBytes, null);
      assert.equal(incomplete.attributedBytes, sum - first - second - shared);
      assert.ok(incomplete.notes.some((note) => note.includes('镜像清单不完整')));
      unreadableImage = undefined;
      await db
        .updateTable('artifacts')
        .set({ pinned_at: now })
        .where('id', '=', standalone)
        .execute();
      blocked = true;
      const partial = await inventory.inspect(server, disk.mount);
      assert.equal(partial.status, 'PARTIAL');
      assert.ok(partial.notes.some((note) => note.includes('Docker')));
      assert.equal(partial.docker.sharedBytes, null);
      if (['tmpfs', 'ext2', 'ext3', 'ext4'].includes(disk.fs))
        assert.equal(partial.items.find((item) => item.path === managed)?.reclaimableBytes, 0);
      assert.ok(requests.every((request) => request.startsWith('GET ')));
      offline = true;
      const failed = await inventory.inspect(server, disk.mount);
      assert.equal(failed.status, 'PARTIAL');
      assert.equal(failed.unattributedBytes, null);
      assert.equal(failed.sampledAt, now);
      offline = false;
      await db
        .updateTable('monitor_hosts')
        .set({ raw_json: JSON.stringify({ boot: randomUUID() }) })
        .where('server_id', '=', server)
        .execute();
      assert.match((await inventory.inspect(server, disk.mount)).notes.join(' '), /已经变化/);
      assert.deepEqual(await readFile(sharedFile), data);
      assert.deepEqual(await readFile(managed), data);
      assert.ok((await lstat(join(workspace, 'pointer'))).isSymbolicLink());
      assert.equal((await lstat(alias)).nlink, 2);
      for (const p of layers) assert.deepEqual(await readFile(join(p, 'content')), data);
    },
  );
}
