const assert = require('node:assert/strict');
const { fixture } = require('./fixture.cjs');
const minimal = 'core,access,credentials,resources,nodes,servers,monitor';
async function check(driver) {
  await fixture(driver, async ({ cli, sql, serve }) => {
    const selected = { VEYOPS_MODULES: minimal };
    cli('check-standalone', { VEYOPS_MODULES: 'core,access,monitor' }, /monitor -> servers/);
    cli('check-standalone', selected);
    for (let attempt = 0; attempt < 2; attempt++) {
      await serve(selected, async ({ get, call }) => {
        const caps = await get('modules');
        assert.deepEqual(caps.enabled, minimal.split(',').sort());
        assert.equal(new Set(caps.timers).size, caps.timers.length);
        assert.ok(caps.timers.includes('SampleServices'));
        assert.ok(!caps.timers.includes('GraphTick'));
        assert.ok(caps.missingOptional.monitor.includes('projects'));
        assert.deepEqual(caps.taskTypes, []);
        assert.equal((await get('nodes')).total, 0);
        await get('service-monitors');
        for (const path of [
          'projects',
          'project-catalog',
          'portal',
          'deployments',
          'ai/providers',
          'operation-schedules',
          'notifications',
          'node-gateways',
        ])
          await call('GET', path, null, 404);
        for (const path of [
          'projects/p/execution-graph/flows/start/run',
          'commands/execute',
          'node-actions/execute',
          'ai/proposals/p/confirm',
          'graph-webhooks/hook',
        ])
          await call('POST', path, {}, 404);
      });
      cli('migrate');
    }
    assert.equal(Number((await sql('select count(*) as n from projects'))[0].n), 0);
    await sql(
      "insert into tasks(id,task_type,created_by,payload_json,available_at,created_at,updated_at) select 'held','GRAPH_MODULE',id,'{}',9007199254740991,0,0 from users where username='root'",
    );
    cli('check-standalone', selected, /held.*GRAPH_MODULE/);
    cli(['serve', '--standalone'], selected, /held.*GRAPH_MODULE/);
    const [held] = await sql("select status,attempt_count from tasks where id='held'");
    assert.equal(held.status, 'PENDING');
    assert.equal(Number(held.attempt_count), 0);
    await sql("update tasks set status='CANCELLED' where id='held'");
    await serve({}, async ({ get }) => {
      const p = await get('modules');
      assert.ok(p.enabled.includes('flows') && p.enabled.includes('ai'));
      assert.ok(p.taskTypes.includes('GRAPH_MODULE'));
      assert.equal(p.timers.filter((n) => n === 'AdvanceProtection').length, 1);
      assert.ok(p.timers.includes('GraphTick'));
    });
    console.log(
      'PASS ' +
        driver +
        ' module selection, scheduler ownership, blocked future work, restart and full default',
    );
  });
}
(async () => {
  for (const driver of ['sqlite', 'postgres']) await check(driver);
})().catch((e) => {
  console.error(e);
  process.exitCode = 1;
});
