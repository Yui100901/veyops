const assert = require('node:assert/strict');
const { withRoom } = require('./upgrade-fixture.cjs');
const { sourceRoom, identities, legacyRead, verifyLegacy } = require('./legacy-room.cjs');
const { createRoom, reviewSchedule, captureRunning } = require('./room.cjs');
const { restoreInFlight } = require('./recovery.cjs');
async function upgrade(room) {
  let state, records;
  const { driver, sql, start, previous, current, hosts, backup, restore } = room;
  const ref = await sourceRoom(room);
  const before = backup('source', previous, 'before');
  console.log(
    'PASS',
    driver,
    'legacy SSH history, grants, group references and verified old backup',
  );
  restore('upgrade', current, before);
  await start('upgrade', current, async (ctx) => {
    await verifyLegacy(ctx, ref);
    console.log(
      'PASS',
      driver,
      'group order, project references, baseline, maintenance, old server links and real two-host SSH',
    );
    state = await createRoom(ctx, room, ref);
    await reviewSchedule(ctx, room, ref, state);
    records = await captureRunning(ctx, room, state);
  });
  assert.deepEqual(await identities(sql, 'upgrade'), ref.identities);
  restore('rollback', previous, before);
  await start('rollback', previous, async (ctx) => legacyRead(ctx, ref));
  assert.deepEqual(await identities(sql, 'rollback'), ref.identities);
  await restoreInFlight(room, ref, state, records);
  for (const [index, host] of hosts.entries()) {
    assert.equal(
      host.dispatched.filter((c) => c.includes('before-node-upgrade')).length,
      index === 0 ? 1 : 0,
    );
    assert.equal(host.dispatched.filter((c) => c.includes('upgraded-node-command')).length, 1);
  }
  console.log('PASS', driver, 'isolated rollback with pre-upgrade binary and no repeated commands');
}
withRoom(process.argv[2], upgrade).catch((e) => {
  console.error(e);
  process.exitCode = 1;
});
