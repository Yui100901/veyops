import 'reflect-metadata';
import assert from 'node:assert/strict';
import { spawn } from 'node:child_process';
import { randomBytes, randomUUID } from 'node:crypto';
import { once } from 'node:events';
import { mkdtemp, rm } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join, resolve } from 'node:path';
import { test } from 'node:test';
import { setTimeout as delay } from 'node:timers/promises';
import { DatabaseService } from '../core/database/database.service';
import { ExternalJobs } from '../modules/external-jobs/external-jobs.service';

test('standalone worker detects a missed external job when the embedded worker is disabled', async () => {
  const dir = await mkdtemp(join(tmpdir(), 'veyops-external-worker-'));
  Object.assign(process.env, {
    NODE_ENV: 'production',
    DATABASE_CLIENT: 'sqlite',
    DATABASE_PATH: join(dir, 'worker.sqlite'),
    DATA_DIR: dir,
    ENCRYPTION_KEY: randomBytes(32).toString('hex'),
    WORKER_ENABLED: 'false',
  });
  const store = new DatabaseService();
  try {
    await store.onModuleInit();
    const db = store.db;
    const user = randomUUID(),
      project = randomUUID(),
      service = randomUUID();
    const stamp = { created_at: Date.now(), updated_at: Date.now() };
    await db
      .insertInto('users')
      .values({
        ...stamp,
        id: user,
        username: 'operator',
        role: 'OPERATOR',
        password_hash: 'fixture',
      })
      .execute();
    await db
      .insertInto('projects')
      .values({ ...stamp, id: project, name: 'Orders', slug: 'orders', created_by: user })
      .execute();
    await db
      .insertInto('services')
      .values({ ...stamp, id: service, project_id: project, name: 'Report', slug: 'report' })
      .execute();

    const due = (Math.floor(Date.now() / 60000) - 2) * 60000;
    const utc = new Date(due);
    const job = await new ExternalJobs(store).create(
      service,
      {
        name: 'daily report',
        cron: `${utc.getUTCMinutes()} ${utc.getUTCHours()} * * *`,
        timeZone: 'UTC',
        graceMinutes: 0,
        subscribe: true,
      },
      user,
      due - 60000,
    );

    // Only the real worker process runs schedulers. No report or manual tick can create this notice.
    const child = spawn(process.execPath, [resolve(__dirname, '../worker.js')], {
      stdio: 'ignore',
      windowsHide: true,
    });
    const exited = once(child, 'exit');
    try {
      const deadline = Date.now() + 35000;
      const notices = db
        .selectFrom('operations_notices')
        .select('event_key')
        .where('user_id', '=', user);
      while (!(await notices.executeTakeFirst())) {
        assert.equal(
          child.exitCode,
          null,
          'standalone worker exited before delivering the overdue notice',
        );
        assert.equal(child.signalCode, null, 'standalone worker was interrupted');
        assert.ok(Date.now() < deadline, 'standalone worker did not scan the overdue job');
        await delay(200);
      }
      assert.deepEqual(await notices.execute(), [{ event_key: job.id + '/' + due + '/alert' }]);
      assert.deepEqual(
        await db
          .selectFrom('external_cycles')
          .select(['due', 'state'])
          .where('job_id', '=', job.id)
          .execute(),
        [{ due, state: 'MISSED' }],
      );
    } finally {
      if (child.exitCode === null && child.signalCode === null) child.kill();
      await exited;
    }
  } finally {
    await store.onApplicationShutdown();
    await rm(dir, { recursive: true, force: true });
  }
});
