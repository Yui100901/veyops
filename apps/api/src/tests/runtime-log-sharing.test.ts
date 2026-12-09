import { Readable } from 'node:stream';
import { EngineError } from '../infrastructure/docker/engine';
import 'reflect-metadata';
import assert from 'node:assert/strict';
import { test } from 'node:test';
import { DatabaseService } from '../core/database/database.service';
import type { SshOptions, SshService, SshTarget } from '../infrastructure/ssh/ssh.service';
import type { ServersService } from '../modules/servers/servers.service';
import { RuntimeLogSamples } from '../modules/service-logs/runtime-log-samples';
import { RuntimeServices } from '../modules/service-logs/runtime-services.service';
import type { ServiceLogsService } from '../modules/service-logs/service-logs.service';
import type { AuditService } from '../modules/audit/audit.service';

const id = 'a'.repeat(64);
const replacement = 'b'.repeat(64);

test('runtime tail shares slow reads and isolates endpoint, full identity, role, limit and redaction scope', async (t) => {
  process.env.DATABASE_CLIENT = 'sqlite';
  process.env.DATABASE_PATH = ':memory:';
  const db = new DatabaseService();
  await db.onModuleInit();
  t.after(() => db.onApplicationShutdown());
  let logReads = 0,
    inventoryReads = 0,
    live = id;
  let masked = 'secret-a';
  let release!: () => void, started!: () => void;
  const gate = new Promise<void>((resolve) => {
    release = resolve;
  });
  const first = new Promise<void>((resolve) => {
    started = resolve;
  });
  let active = true;
  let invocation = 'c'.repeat(32),
    replaceDuringRead = false;
  const ssh = {
    withDocker: async (target: SshTarget, _opts: unknown, run: (e: unknown) => Promise<unknown>) =>
      run({
        json: async (path: string) => {
          if (path === '/info') return { ID: target.id };
          if (!path.includes(live)) throw new EngineError(404);
          return { Id: live, Name: '/same-name', Config: { Tty: true } };
        },
        stream: async (path: string) => {
          assert.ok(path.includes(live));
          logReads++;
          started();
          await gate;
          return Readable.from([Buffer.from(target.id + ' ' + live[0] + ' secret-a secret-b')]);
        },
      }),
    async execute(target: SshTarget, raw: string, opts: SshOptions) {
      const cmd = raw.replaceAll("'\"'\"'", "'");
      if (cmd.includes('docker ps') || cmd.includes('list-units')) inventoryReads++;
      if (cmd.includes('systemctl show --property=Id,') && !cmd.includes('journalctl'))
        return {
          exitCode: 0,
          stdout:
            'Id=api.service\nLoadState=loaded\nActiveState=' +
            (active ? 'active' : 'inactive') +
            '\nInvocationID=' +
            invocation,
        };
      if (cmd.includes('journalctl')) {
        assert.equal(cmd.includes("_SYSTEMD_INVOCATION_ID='" + invocation + "'"), active);
        assert.ok(
          cmd.includes(
            'systemctl show --property=Id,LoadState,ActiveState,InvocationID,StateChangeTimestampMonotonic',
          ),
        );
        if (replaceDuringRead) {
          active = true;
          invocation = 'd'.repeat(32);
          opts.onData?.('VEYOPS_RUNTIME_UNIT_CHANGED\n', 'stderr');
          replaceDuringRead = false;
          return { exitCode: 1, stdout: 'discard old invocation' };
        }
        return { exitCode: 0, stdout: invocation };
      }
      throw Error('unexpected SSH command');
    },
  };
  const get = async (serverId: string) => ({ id: serverId, host: serverId });
  const servers = { get, sshTarget: get };
  const logs = { redactionValues: async () => [masked] };
  const service = new RuntimeServices(
    db,
    ssh as unknown as SshService,
    servers as unknown as ServersService,
    logs as unknown as ServiceLogsService,
    {} as AuditService,
  );
  const tail = (cursor?: string) => service.tail('host-a', 'DOCKER', id, 50, 'VIEWER', cursor);
  const firstRead = tail();
  await first;
  const others = Array.from({ length: 9 }, () => tail());
  // Let all followers join the slow in-flight sample before releasing SSH.
  await new Promise<void>((resolve) => setImmediate(resolve));
  assert.equal(logReads, 1);
  release();
  const results = await Promise.all([firstRead, ...others]);
  for (const value of results) assert.deepEqual(value, results[0]);
  assert.deepEqual(results[0]!.lines, ['host-a a [REDACTED] secret-b']);
  const cursor = results[0]!.cursor;
  const same = await tail(cursor);
  assert.deepEqual(same.lines, []);
  assert.equal(same.unchanged, true);
  assert.equal(logReads, 1);
  const otherHost = await service.tail('host-b', 'DOCKER', id, 50, 'VIEWER', cursor);
  assert.deepEqual(otherHost.lines, ['host-b a [REDACTED] secret-b']);
  const operator = await service.tail('host-a', 'DOCKER', id, 50, 'OPERATOR', cursor);
  assert.equal(operator.unchanged, false);
  const limit = await service.tail('host-a', 'DOCKER', id, 100, 'VIEWER', cursor);
  assert.equal(limit.unchanged, false);
  masked = 'secret-b';
  assert.deepEqual((await tail(cursor)).lines, ['host-a a secret-a [REDACTED]']);
  assert.equal(logReads, 5);
  live = replacement;
  await assert.rejects(tail(cursor), /未找到该实例/);
  assert.deepEqual(
    (await service.tail('host-a', 'DOCKER', replacement, 50, 'VIEWER', cursor)).lines,
    ['host-a b secret-a [REDACTED]'],
  );
  assert.equal(inventoryReads, 0);

  replaceDuringRead = true;
  const unitTail = (cursor?: string) =>
    service.tail('host-a', 'SYSTEMD', 'api.service', 50, 'VIEWER', cursor);
  await assert.rejects(unitTail(), /实例已改变/);
  const afterRestart = await unitTail();
  assert.deepEqual(afterRestart.lines, ['d'.repeat(32)]);
  invocation = 'e'.repeat(32);
  const next = await unitTail(afterRestart.cursor);
  assert.equal(next.unchanged, false);
  assert.deepEqual(next.lines, [invocation]);
  active = false;
  invocation = '0'.repeat(32);
  replaceDuringRead = true;
  await assert.rejects(unitTail(next.cursor), /实例已改变/);
});

test('expired samples are read again on demand while an unchanged tail stays off the wire', async (t) => {
  t.mock.timers.enable({ apis: ['Date'], now: 10_000 });
  const samples = new RuntimeLogSamples();
  let text = 'first',
    reads = 0;
  const get = (cursor?: string) =>
    samples.get('fixture', cursor, async () => {
      reads++;
      return [text];
    });
  const first = await get();
  t.mock.timers.tick(5001);
  assert.equal(reads, 1);
  const again = await get(first.cursor);
  assert.deepEqual(again.lines, []);
  assert.equal(again.unchanged, true);
  assert.ok(again.observedAt > first.observedAt);
  assert.equal(reads, 2);
  text = 'next';
  t.mock.timers.tick(5001);
  const changed = await get(first.cursor);
  assert.equal(changed.unchanged, false);
  assert.deepEqual(changed.lines, ['next']);
  assert.equal(reads, 3);
});
