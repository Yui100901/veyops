import 'reflect-metadata';
import assert from 'node:assert/strict';
import { test } from 'node:test';
import { DatabaseService } from '../core/database/database.service';
import { samplingQueueMetrics } from '../modules/service-logs/sampling-queue-metrics';
import {
  insertMonitorLocation,
  replaceMonitorLocations,
} from '../modules/service-logs/service-log-config';

test('sampling queue metrics separate leased, overdue, never sampled and disabled sources', async () => {
  Object.assign(process.env, { DATABASE_CLIENT: 'sqlite', DATABASE_PATH: ':memory:' });
  const store = new DatabaseService();
  await store.onModuleInit();
  const db = store.db;
  const monitor = {
    id: 'monitor',
    name: 'test',
    project_id: null,
    service_id: null,
    revision: 1,
    runtime_name: null,
  };
  const config = (unit: string) => ({
    serverId: 'host',
    type: 'SYSTEMD' as const,
    selector: { kind: 'SYSTEMD_UNIT' as const, unit: unit + '.service' },
    logsEnabled: true,
    monitorEnabled: true,
    alertsEnabled: false,
  });
  try {
    await db
      .insertInto('servers')
      .values({
        id: 'host',
        name: 'test',
        host: 'example',
        username: 'ops',
        created_at: 1,
        updated_at: 1,
      })
      .execute();
    await db.insertInto('service_monitors').values(monitor).execute();
    await db.transaction().execute(async (tx) => {
      for (const id of ['waiting', 'old', 'recent', 'removed']) {
        const input = config(id);
        await insertMonitorLocation(tx, monitor, id, input, JSON.stringify(input.selector), 1000);
      }
    });
    await db
      .updateTable('service_monitor_observations')
      .set({
        checked_at: 6000,
        next_at: 9000,
        lease_until: 11000,
      })
      .where('location_id', '=', 'old')
      .execute();
    await db
      .updateTable('service_monitor_observations')
      .set({
        checked_at: 9900,
        next_at: 12000,
      })
      .where('location_id', '=', 'recent')
      .execute();
    await db
      .updateTable('service_log_sources')
      .set({
        succeeded_at: 5000,
        attempted_at: 9900,
        next_at: 11000,
      })
      .where('id', '=', 'old')
      .execute();
    await db
      .updateTable('service_log_sources')
      .set({ enabled: 0 })
      .where('id', '=', 'recent')
      .execute();
    await db
      .updateTable('service_log_sources')
      .set({ removed_at: 8000 })
      .where('id', '=', 'removed')
      .execute();

    const metrics = await samplingQueueMetrics(db, 10000);
    assert.equal(metrics.asOf, 10000);
    assert.deepEqual(metrics.state, {
      sources: 3,
      dueCount: 1,
      dueWithoutTimestamp: 0,
      oldestDueAgeMs: 9000,
      unsampledCount: 1,
      latestSampleAt: 9900,
      ageP50Ms: 100,
      ageP95Ms: 4000,
    });
    assert.deepEqual(metrics.logs, {
      sources: 2,
      dueCount: 1,
      dueWithoutTimestamp: 0,
      oldestDueAgeMs: 9000,
      unsampledCount: 1,
      latestSampleAt: 5000,
      ageP50Ms: 5000,
      ageP95Ms: 5000,
    });
    // A missing legacy state row has no historical due timestamp. It is still waiting.
    await db
      .deleteFrom('service_monitor_observations')
      .where('location_id', '=', 'waiting')
      .execute();
    const legacy = (await samplingQueueMetrics(db, 10000)).state;
    assert.equal(legacy.dueCount, 1);
    assert.equal(legacy.dueWithoutTimestamp, 1);
    assert.equal(legacy.oldestDueAgeMs, null);

    await db
      .transaction()
      .execute((tx) =>
        replaceMonitorLocations(tx, monitor, [{ ...config('old'), monitorEnabled: false }]),
      );
    const enabledAt = Date.now();
    await db.transaction().execute((tx) => replaceMonitorLocations(tx, monitor, [config('old')]));
    const reenabled = await samplingQueueMetrics(db);
    assert.equal(reenabled.state.sources, 1);
    assert.equal(reenabled.state.dueCount, 1);
    assert.equal(reenabled.state.latestSampleAt, null);
    assert.equal(reenabled.state.ageP95Ms, null);
    assert.equal(reenabled.state.dueWithoutTimestamp, 0);
    assert.ok(reenabled.state.oldestDueAgeMs! <= reenabled.asOf - enabledAt);
    await db.updateTable('servers').set({ is_active: 0 }).where('id', '=', 'host').execute();
    const disabled = await samplingQueueMetrics(db);
    assert.equal(disabled.state.sources, 0);
    assert.equal(disabled.logs.sources, 0);
  } finally {
    await store.onApplicationShutdown();
  }
});
