import 'reflect-metadata';
import assert from 'node:assert/strict';
import { randomUUID } from 'node:crypto';
import {
  appendFileSync,
  existsSync,
  mkdirSync,
  mkdtempSync,
  rmSync,
  symlinkSync,
  unlinkSync,
  writeFileSync,
} from 'node:fs';
import { tmpdir } from 'node:os';
import { basename, dirname, join, resolve } from 'node:path';
import { after, test } from 'node:test';
import type { Insertable } from 'kysely';
import type { DatabaseService } from '../core/database/database.service';
import type { TasksTable } from '../core/database/schema';

// Set fixture paths before loading the configuration module.
const directory = mkdtempSync(join(tmpdir(), 'veyops-task-log-cleanup-'));
process.env.DATA_DIR = directory;
process.env.DATABASE_CLIENT = 'sqlite';
process.env.DATABASE_PATH = ':memory:';

const fixtures = Promise.all([
  import('../core/database/database.service.js'),
  import('../modules/tasks/task-log.service.js'),
  import('../modules/tasks/tasks.service.js'),
  import('../modules/audit/audit.service.js'),
  import('./helpers/isolated-postgres.js'),
]);

after(() => {
  assert.equal(resolve(tmpdir(), basename(directory)), resolve(directory));
  rmSync(directory, { recursive: true, force: true });
});

async function checkLogLifecycle(database: DatabaseService) {
  const [, { TaskLogService }, { TasksService }, { AuditService }] = await fixtures;
  const logStore = new TaskLogService();
  const tasks = new TasksService(
    database,
    logStore,
    undefined,
    undefined,
    new AuditService(database),
  );
  const db = database.db;
  const now = Date.now();
  const old = Date.UTC(2020, 0, 1);
  const user = { id: randomUUID(), username: randomUUID(), role: 'OPERATOR' as const };
  await db
    .insertInto('users')
    .values({
      id: user.id,
      username: user.username,
      password_hash: 'fixture',
      created_at: now,
      updated_at: now,
    })
    .execute();

  async function makeTask(overrides: Partial<Insertable<TasksTable>> = {}) {
    const id = randomUUID();
    const key = logStore.key(id, Number(overrides.created_at ?? old));
    await db
      .insertInto('tasks')
      .values({
        id,
        task_type: 'COMMAND',
        status: 'SUCCESS',
        payload_json: '{}',
        name: 'fixture',
        created_by: user.id,
        created_at: old,
        finished_at: old,
        updated_at: old,
        log_file_key: key,
        ...overrides,
      })
      .execute();
    return { id, key };
  }

  const live = await makeTask();
  const server = randomUUID();
  logStore.append(live.id, live.key, 'completed log\n');
  logStore.appendTarget(live.key, server, '回显 password=value\n');
  assert.deepEqual(await logStore.cleanupDeleted(db, [live.id]), { failed: 0, more: false });
  assert.equal((await tasks.logs(live.id)).content, 'completed log\n');
  assert.equal((await tasks.get(live.id)).canDelete, true);
  assert.equal(logStore.readTarget(live.key, server).content, '回显 password=[REDACTED]\n');
  await assert.rejects(tasks.remove(live.id, { ...user, id: randomUUID() }), /仅执行者和管理员/);
  const active = await makeTask({ status: 'RUNNING', finished_at: null });
  logStore.append(active.id, active.key, 'ok ');
  const character = Buffer.from('行');
  const logPath = logStore.path(active.key);
  appendFileSync(logPath, character.subarray(0, 1));
  assert.deepEqual(await tasks.logs(active.id), { content: 'ok ', nextOffset: 3 });
  assert.deepEqual(await tasks.logs(active.id, 3), { content: '', nextOffset: 3 });
  appendFileSync(logPath, character.subarray(1));
  assert.deepEqual(await tasks.logs(active.id, 3), { content: '行', nextOffset: 6 });
  assert.equal((await tasks.get(active.id)).canDelete, undefined);
  await assert.rejects(tasks.remove(active.id, user), /任务结束后才可以删除/);
  const graphTask = await makeTask({ idempotency_key: 'execution-flow:' + randomUUID() });
  assert.equal((await tasks.get(graphTask.id)).canDelete, undefined);
  await assert.rejects(tasks.remove(graphTask.id, user), /所属执行流/);

  // A committed deletion waiting for its first cleanup can be recovered by the worker.
  const pending = await makeTask({ deleted_at: now });
  logStore.append(pending.id, pending.key, 'waiting for cleanup');
  const foreign = await makeTask({ deleted_at: now, log_file_key: live.key });
  assert.deepEqual(await logStore.cleanupDeleted(db), { failed: 1, more: false });
  assert.equal(existsSync(logStore.path(pending.key)), false);
  assert.equal(existsSync(logStore.path(live.key)), true);
  assert.equal(existsSync(logStore.path(live.key + '.targets')), true);

  await tasks.remove(live.id, user);
  await assert.rejects(tasks.get(live.id), /任务不存在/);
  await assert.rejects(tasks.logs(live.id), /任务不存在/);
  assert.equal(
    (await tasks.list()).some(({ id }) => id === live.id),
    false,
  );
  assert.equal(
    (await tasks.center({})).items.some(({ id }) => id === live.id),
    false,
  );
  assert.equal(existsSync(logStore.path(live.key)), false);
  assert.equal(existsSync(logStore.path(live.key + '.targets')), false);
  const deleted = await db
    .selectFrom('tasks')
    .selectAll()
    .where('id', '=', live.id)
    .executeTakeFirstOrThrow();
  assert.notEqual(deleted.deleted_at, null);
  assert.equal(deleted.log_file_key, null);
  assert.equal(
    (
      await db
        .selectFrom('audit_logs')
        .select('action')
        .where('resource_id', '=', live.id)
        .executeTakeFirst()
    )?.action,
    'task.delete',
  );
  assert.equal(
    (
      await db
        .selectFrom('tasks')
        .select('log_file_key')
        .where('id', '=', foreign.id)
        .executeTakeFirst()
    )?.log_file_key,
    live.key,
  );

  const linkedAt = Date.UTC(2019, 1, 1);
  const linkedTask = await makeTask({ created_at: linkedAt, deleted_at: now });
  const external = mkdtempSync(join(directory, 'external-'));
  const link = dirname(logStore.path(linkedTask.key));
  mkdirSync(dirname(link), { recursive: true });
  writeFileSync(join(external, `${linkedTask.id}.log`), 'keep');
  symlinkSync(external, link, 'junction');
  try {
    assert.deepEqual(await logStore.cleanupDeleted(db, [linkedTask.id]), {
      failed: 1,
      more: false,
    });
    assert.equal(existsSync(join(external, `${linkedTask.id}.log`)), true);
  } finally {
    unlinkSync(link);
  }
}

test('SQLite task logs follow the lifetime of their owning record', async () => {
  const [{ DatabaseService }] = await fixtures;
  const database = new DatabaseService();
  try {
    await database.onModuleInit();
    await checkLogLifecycle(database);
  } finally {
    await database.onApplicationShutdown();
  }
});

test(
  'PostgreSQL task logs follow the lifetime of their owning record',
  {
    skip: !process.env.VEYOPS_TEST_POSTGRES_URL,
  },
  async (context) => {
    const [, , , , { createPostgresTestDatabase }] = await fixtures;
    await checkLogLifecycle(await createPostgresTestDatabase(context));
  },
);
