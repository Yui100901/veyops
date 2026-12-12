// Run against a restored fixture using the production module graph.
const assert = require('node:assert/strict');
const { createApp } = require('../../apps/api/dist/bootstrap');
const { DatabaseService } = require('../../apps/api/dist/core/database/database.service');
const {
  PipelineTriggersService,
} = require('../../apps/api/dist/modules/pipeline-triggers/pipeline-triggers.service');
const { ModulesContainer } = require('@nestjs/core');
const { Logger } = require('@nestjs/common');

async function main() {
  Logger.overrideLogger(['error']);
  const app = await createApp();
  try {
    await app.listen(0, '127.0.0.1');
    const base = (await app.getUrl()) + '/api/v1';
    const login = await fetch(base + '/auth/login', {
      method: 'POST',
      headers: { 'content-type': 'application/json' },
      body: JSON.stringify({ username: 'root', password: process.env.ADMIN_PASSWORD }),
    });
    assert.equal(login.status, 201);
    const cookie = login.headers.getSetCookie()[0].split(';')[0];
    const pipeline = '10000000-0000-4000-8000-000000000080';
    const db = app.get(DatabaseService).db;
    const hook = await db
      .selectFrom('pipeline_webhooks')
      .select('enabled')
      .where('pipeline_id', '=', pipeline)
      .executeTakeFirstOrThrow();
    const poll = await db
      .selectFrom('pipeline_triggers')
      .select('status')
      .where('pipeline_id', '=', pipeline)
      .executeTakeFirstOrThrow();
    assert.equal(hook.enabled, 1);
    assert.equal(poll.status, 'ACTIVE');
    assert.equal(
      [...app.get(ModulesContainer).values()].some((module) =>
        module.providers.has(PipelineTriggersService),
      ),
      false,
    );
    for (const [method, path] of [
      ['POST', '/webhooks/gitea/' + pipeline],
      ['POST', '/pipelines/' + pipeline + '/triggers'],
      ['GET', '/pipelines/' + pipeline + '/webhook'],
    ]) {
      const res = await fetch(base + path, { method, headers: { cookie } });
      assert.equal(res.status, 404, method + ' ' + path);
    }
  } finally {
    await app.close();
  }
}
main().catch((error) => {
  console.error(error);
  process.exitCode = 1;
});
