// Keep the original success, uncertainty, idempotency and handback checks.
// Only Go can take over a migrated database. Never clear or shorten its lease.
const assert = require('node:assert/strict');
const { randomUUID } = require('node:crypto');
const { setTimeout: delay } = require('node:timers/promises');
const { fixture, eventually } = require('../platform/fixture.cjs');
const { withSSHServer } = require('../node-management/fixtures.cjs');

async function handoff(driver) {
  await fixture(driver, async ({ sql, serve, cli }) => {
    const state = async (id) =>
      (await sql('select status, error_summary, attempt_count from tasks where id=?', id))[0];
    const status = (id, expected) =>
      eventually(async () => (await state(id)).status === expected, 90000);
    await withSSHServer(
      'handoff',
      async ({ credentialInput, port, dispatched, fingerprint }) => {
        let done, uncertain, fresh, completed, pending, next;
        const run = (ctx, body) => ctx.post('commands/execute', body);
        await serve(
          {},
          async (ctx) => {
            const cred = await ctx.post('credentials', credentialInput);
            const server = await ctx.post('servers', {
              name: 'handoff',
              username: 'runner',
              host: '127.0.0.1',
              port,
              credentialId: cred.id,
              hostKeyFingerprint: fingerprint,
            });
            const serverIds = [server.id];
            const { targetHash } = await ctx.post('commands/preview', { serverIds });
            const input = (command) => ({
              serverIds,
              command,
              confirmed: true,
              expectedTargetHash: targetHash,
              confirmationId: randomUUID(),
            });
            done = input('fixture-output');
            uncertain = input('fixture-pending');
            fresh = input('fixture-output');
            completed = await run(ctx, done);
            await status(completed.id, 'SUCCESS');
            pending = await run(ctx, uncertain);
            await eventually(() => dispatched.includes('fixture-pending'));
          },
          undefined,
          undefined,
          { crashAfterVerify: true },
        );
        if (driver === 'sqlite') await delay(46000);
        cli('check-standalone');
        await serve({}, async (ctx) => {
          assert.equal((await run(ctx, done)).id, completed.id);
          assert.equal((await run(ctx, uncertain)).id, pending.id);
          await status(pending.id, 'NEEDS_ATTENTION');
          const unknown = await state(pending.id);
          assert.equal(Number(unknown.attempt_count), 1);
          assert.ok(unknown.error_summary);
          const late = await sql('select status from task_steps where task_id=?', pending.id);
          assert.deepEqual(
            late.map((s) => s.status),
            ['NEEDS_ATTENTION'],
          );
          next = await run(ctx, fresh);
          await status(next.id, 'SUCCESS');
        });
        await serve({}, async (ctx) => {
          assert.equal((await run(ctx, fresh)).id, next.id);
          assert.equal((await run(ctx, uncertain)).id, pending.id);
          assert.deepEqual(
            dispatched.filter((s) => s.startsWith('fixture-')),
            ['fixture-output', 'fixture-pending', 'fixture-output'],
          );
          for (const item of [completed, pending, next])
            assert.equal(Number((await state(item.id)).attempt_count), 1);
          assert.equal((await state(pending.id)).status, 'NEEDS_ATTENTION');
          console.log(
            'PASS',
            driver,
            'Go worker SIGKILL and restart, one dispatch per confirmation, missing receipt retained',
          );
        });
      },
      (command, channel) => {
        if (command === 'fixture-pending') {
          channel.write('执行中\n');
          return null;
        }
        return 'Linux\nVEYOPS_OS=Linux\n';
      },
    );
  });
}
if (require.main === module)
  handoff(process.argv[2]).catch((error) => {
    console.error(error);
    process.exitCode = 1;
  });
module.exports = { handoff };
