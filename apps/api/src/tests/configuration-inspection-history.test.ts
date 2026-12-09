import 'reflect-metadata';
import assert from 'node:assert/strict';
import { test } from 'node:test';
import { DatabaseService } from '../core/database/database.service';
import { recordConfigurationSamples } from '../modules/servers/configuration-inspection-history';
import {
  createPostgresService,
  postgresTestUrl,
  withIsolatedPostgres,
} from './helpers/isolated-postgres';

async function history(database: DatabaseService) {
  try {
    await database.onModuleInit();
    const record = async (at: number, docker: string | null, reference = 'baseline:1') => {
      const { hosts } = await database.db.transaction().execute((tx) =>
        recordConfigurationSamples(
          tx,
          'group',
          reference,
          ['docker'],
          { docker: reference === 'baseline:1' ? '1' : '2' },
          [
            {
              serverId: 'host-a',
              serverName: 'A',
              sampledAt: at,
              status: docker === null ? 'UNAVAILABLE' : 'OK',
              facts: docker === null ? {} : { docker },
            },
          ],
        ),
      );
      return hosts[0]!;
    };
    await record(10, '1');
    const drift = await record(20, '2');
    assert.equal(drift.fields[0]!.firstDifferentAt, 20);
    assert.equal(drift.fields[0]!.changed, true);
    assert.deepEqual(await record(20, '2'), drift);
    await record(30, '2', 'live');
    assert.equal((await record(40, '2')).fields[0]!.firstDifferentAt, 20);
    const late = await record(25, null);
    assert.equal(late.lastSuccessfulAt, 20);
    assert.equal(late.fields[0]!.previous, '2');
    assert.equal((await record(45, null)).lastSuccessfulAt, 40);
    await record(50, '1');
    assert.equal((await record(60, '3')).fields[0]!.firstDifferentAt, 60);
    // A late observation becomes part of the known history for subsequent reports.
    await record(55, '3');
    assert.equal((await record(70, '3')).fields[0]!.firstDifferentAt, 55);
    assert.equal((await record(75, null)).lastSuccessfulAt, 70);
    await record(72, '1');
    const stillOffline = await record(80, null);
    assert.equal(stillOffline.lastSuccessfulAt, 72);
    assert.equal(stillOffline.fields[0]!.previous, '1');
    const count = await database.db
      .selectFrom('configuration_host_readings')
      .where('server_id', '=', 'host-a')
      .where('field', '=', 'docker')
      .where('sampled_at', '=', 20)
      .select((eb) => eb.fn.countAll<number>().as('n'))
      .executeTakeFirstOrThrow();
    assert.equal(Number(count.n), 1);
  } finally {
    await database.onApplicationShutdown();
  }
}

test('SQLite comparison history excludes the same sample and preserves earlier baselines when batches finish out of order', async () => {
  process.env.DATABASE_CLIENT = 'sqlite';
  process.env.DATABASE_PATH = ':memory:';
  await history(new DatabaseService());
});
test(
  'PostgreSQL comparison history excludes the same sample and preserves earlier baselines when batches finish out of order',
  { skip: !postgresTestUrl },
  () => withIsolatedPostgres(postgresTestUrl!, (url) => history(createPostgresService(url))),
);
