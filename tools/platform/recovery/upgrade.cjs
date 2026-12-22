const assert = require('node:assert/strict');
const { restrict, incident, reconcile } = require('./reconcile.cjs');
const { readFile } = require('node:fs/promises');
const { join } = require('node:path');
const { change } = require('../module-lifecycle.cjs');
const { installations } = require('../fixture.cjs');
const { withPeer } = require('../../node-management/gateway-fixture.cjs');
const { builder, populate } = require('./history-fixture.cjs');
const { verify, credentialUses, ledger, snapshot } = require('./checks.cjs');

function create(copy, dir, binary = copy.bin) {
  copy.cli(['backup', 'create', dir], {}, undefined, binary);
  copy.cli(['backup', 'verify', dir], {}, undefined, binary);
}
function restore(copy, dir, binary = copy.bin) {
  copy.cli(['backup', 'verify', dir], {}, undefined, binary);
  copy.cli(['backup', 'restore', dir], {}, undefined, binary);
}
async function boots(copy, extra, work) {
  let hash;
  for (const preset of ['full', 'operations', 'full']) {
    const opts = { ...extra, VEYOPS_PRESET: preset };
    copy.cli('migrate', opts);
    copy.cli('check-standalone', opts);
    const current = await ledger(copy);
    if (hash) assert.equal(current, hash);
    else hash = current;
    await copy.serve(opts, async (ctx) => {
      const { enabled } = await ctx.get('modules');
      assert.equal(enabled.includes('projects'), preset === 'full');
      assert.ok(enabled.includes('operations'));
      if (preset === 'operations') await ctx.call('GET', 'projects', null, 404);
      await work(ctx, preset);
    });
    assert.equal(await ledger(copy), hash);
  }
}

async function run(driver) {
  const old = process.env.VEYOPS_BASE_BINARY;
  assert.ok(old && old !== (process.env.VEYOPS_BINARY || process.env.VEYOPS_NODE_BINARY));
  await installations(
    driver,
    ['source', 'upgrade', 'rollback', 'restored', 'empty'],
    async ({ source, upgrade, rollback, restored, empty }, workspace) =>
      builder(workspace, async (ssh) =>
        withPeer(async (peer, trust) => {
          let ref, adminID;
          await boots(empty, trust, async (ctx) => {
            const id = (await ctx.get('auth/me')).id;
            assert.ok(id);
            if (adminID) assert.equal(id, adminID);
            adminID = id;
            for (const table of [
              'node_action_targets',
              'project_resource_grants',
              'flow_event_starts',
            ])
              assert.deepEqual(await empty.sql('select * from ' + table), []);
          });
          console.log(
            'PASS',
            driver,
            'clean install, operations, full, stable ledger and no grants',
          );
          source.cli('migrate', {}, undefined, old);
          await source.serve(
            trust,
            async (ctx) => {
              ref = await populate(ctx, peer, ssh, source.sql);
              ref.uses = await credentialUses(ctx, source.sql);
              await verify(ctx, source, ref, false);
            },
            old,
          );
          console.log(
            'PASS',
            driver,
            'historical SSH delivery, approval, artifact, HTTPS device receipts and mixed groups',
          );
          const hashes = await snapshot(source),
            initial = await ledger(source, 7);
          const before = join(workspace, 'before');
          create(source, before, old);
          restore(upgrade, before);
          await boots(upgrade, trust, async (ctx, preset) => {
            assert.deepEqual(await snapshot(upgrade), hashes);
            if (preset === 'full') await verify(ctx, upgrade, ref);
            assert.equal(peer.actions.length, 2);
            assert.equal(await ssh.deliver(), 'one');
          });
          console.log(
            'PASS',
            driver,
            'old backup, 7 -> 21 migrations, restarts, unchanged IDs and no duplicate actions',
          );
          const after = join(workspace, 'after'),
            evidence = join(workspace, 'incident');
          // A default installation with only some modules enabled must not
          // silently become a full installation when restored into a new root.
          const plan = JSON.parse(
            upgrade.cli([
              'modules',
              'install',
              '--preset',
              'full',
              '--enable',
              'delivery,operations,actions,https,telemetry,monitor,logs,notifications',
            ]),
          );
          assert.ok(
            plan.created && plan.installed.includes('mqtt') && !plan.enabled.includes('mqtt'),
          );
          const onDisk = await readFile(join(upgrade.root, 'modules.json'), 'utf8');
          let selected = plan,
            revision;
          const limited = async (ctx) => {
            const state = await ctx.get('modules');
            for (const key of ['enabled', 'installed', 'timers', 'subscriptions', 'taskTypes']) {
              assert.deepEqual(state[key], selected[key], key);
              assert.equal(new Set(state[key]).size, state[key].length);
            }
            await ctx.call('GET', 'node-mqtt', null, 404);
            if (revision) {
              await ctx.call('GET', 'service-monitors', null, 404);
              const history = await ctx.get('modules/manage');
              assert.equal(history.current.revision, revision);
              assert.equal(history.current.phase, 'DISABLED');
              assert.equal(history.history.length, 1);
            }
          };
          // Check both layers. The manifest enables monitoring, but a later
          // administrative change has disabled it on this instance.
          await upgrade.serve(trust, async (ctx) => {
            await limited(ctx);
            const result = await change(ctx, 'monitor', 'DISABLE', 'DISABLED');
            revision = result.revision;
            assert.ok(revision);
            selected = await ctx.get('modules');
            assert.ok(plan.enabled.includes('monitor') && !selected.enabled.includes('monitor'));
          });
          create(upgrade, after);
          const migrated = await ledger(upgrade);
          let effect;
          await upgrade.serve(trust, async (ctx) => {
            await limited(ctx);
            effect = await incident(ctx, upgrade, ref, peer);
          });
          // Stop the only executor, retain the actual post-snapshot state, and
          // compare it with separate offline restores before any takeover.
          create(upgrade, evidence);
          const retained = await snapshot(upgrade);
          for (const change of ['identities', 'gateway', 'targets', 'receipts', 'audit'])
            assert.notEqual(retained[change], hashes[change]);
          restore(restored, after);
          assert.equal(await readFile(join(restored.root, 'modules.json'), 'utf8'), onDisk);
          assert.deepEqual(JSON.parse(restored.cli(['modules', 'check'])).enabled, plan.enabled);
          restored.cli('migrate');
          restored.cli('check-standalone');
          assert.equal(await ledger(restored), migrated);
          assert.deepEqual(await snapshot(restored), hashes);
          await reconcile(restored, upgrade, ref, effect);
          await restored.serve(trust, async (ctx) => {
            await limited(ctx);
            await verify(ctx, restored, ref);
            await restrict(ctx, restored, ref);
          });
          await restored.serve(trust, limited);
          assert.equal(peer.actions.length, 3);
          console.log(
            'PASS',
            driver,
            'installed and enabled modules preserved, stale backup reconciled offline, access restricted, binding replaced, report identity rotated, no replay',
          );
          restore(rollback, before, old);
          rollback.cli('migrate', {}, undefined, old);
          assert.equal(await ledger(rollback, 7), initial);
          assert.deepEqual(await snapshot(rollback), hashes);
          await reconcile(rollback, upgrade, ref, effect);
          await rollback.serve(
            trust,
            async (ctx) => {
              await verify(ctx, rollback, ref, false);
              await restrict(ctx, rollback, ref);
            },
            old,
          );
          assert.equal(peer.actions.length, 3);
          assert.deepEqual(await snapshot(upgrade), retained);
          upgrade.cli(['backup', 'verify', evidence]);
          assert.equal(await ssh.deliver(), 'one');
          assert.deepEqual(await snapshot(source), hashes);
          assert.equal(await ledger(source, 7), initial);
          console.log(
            'PASS',
            driver,
            'verified old standalone host from a separate pre-upgrade copy',
          );
        }),
      ),
  );
}
async function main() {
  for (const driver of process.argv.length > 2 ? process.argv.slice(2) : ['sqlite', 'postgres'])
    await run(driver);
}
main().catch((e) => {
  console.error(e);
  process.exitCode = 1;
});
