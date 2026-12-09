import assert from 'node:assert/strict';
import test from 'node:test';
import BetterSqlite3 from 'better-sqlite3';
import { Kysely, Migrator, NO_MIGRATIONS, SqliteDialect, sql } from 'kysely';
import {
  createPostgresService,
  postgresTestUrl,
  withIsolatedPostgres,
} from '../../tests/helpers/isolated-postgres';
import { migrationProvider } from './migrations';
import { migrateSqlite } from './database.service';
import { initialGraphDraft } from './execution-graphs-migration';
import type { Database } from './schema';

const now = 1_800_000_000_000;
const artifactBytes = 3_000_000_000;

async function verifyUpgrade(db: Kysely<Database>, migrator: Migrator, schema?: string) {
  const tables = async () =>
    (await db.introspection.getTables()).filter((table) => !schema || table.schema === schema);
  const initial = await migrator.migrateTo('001_initial');
  assert.ifError(initial.error);
  await db
    .insertInto('users')
    .values({
      id: 'existing-user',
      username: 'existing',
      role: 'ADMIN',
      password_hash: 'test-hash',
      created_at: now,
      updated_at: now,
    })
    .execute();
  await db
    .insertInto('projects')
    .values({
      id: 'project',
      name: 'Existing project',
      slug: 'existing',
      created_by: 'existing-user',
      created_at: now,
      updated_at: now,
    })
    .execute();
  await db
    .insertInto('services')
    .values({
      id: 'service',
      project_id: 'project',
      name: 'Existing service',
      slug: 'existing',
      created_at: now,
      updated_at: now,
    })
    .execute();
  await db
    .insertInto('projects')
    .values({
      id: 'legacy-dependent-project',
      name: 'Legacy dependent project',
      slug: 'legacy-dependent',
      created_by: 'existing-user',
      created_at: now,
      updated_at: now,
    })
    .execute();
  await sql`insert into project_dependencies (id, project_id, depends_on_project_id)
    values ('legacy-dependency', 'legacy-dependent-project', 'project')`.execute(db);
  await db
    .insertInto('artifacts')
    .values({
      id: 'artifact',
      project_id: 'project',
      service_id: 'service',
      artifact_type: 'FILE',
      storage_type: 'LOCAL_FILE',
      storage_key: 'historical.tar.gz',
      size_bytes: artifactBytes,
      created_at: now,
    })
    .execute();
  await db
    .insertInto('command_templates')
    .values({
      id: 'existing-template',
      name: 'Existing command template',
      command_text: 'uname -a',
      created_by: 'existing-user',
      created_at: now,
    })
    .execute();

  await db
    .insertInto('servers')
    .values(
      ['one', 'two'].map((id) => ({
        id,
        name: id,
        host: `${id}.test`,
        username: 'ops',
        created_at: now,
        updated_at: now,
      })),
    )
    .execute();
  await db
    .insertInto('environments')
    .values({
      id: 'env',
      project_id: 'project',
      name: 'Testing',
      slug: 'testing',
      created_at: now,
      updated_at: now,
    })
    .execute();
  await db
    .insertInto('deployment_targets')
    .values({
      id: 'legacy-target',
      name: 'Legacy release',
      strategy: 'SEQUENTIAL',
      max_parallel: 2,
      failure_policy: 'STOP',
      created_at: now,
      updated_at: now,
    })
    .execute();
  await db
    .insertInto('deployment_target_servers')
    .values([
      { target_id: 'legacy-target', server_id: 'one', sort_order: 1 },
      { target_id: 'legacy-target', server_id: 'two', sort_order: 0 },
    ])
    .execute();
  await db
    .insertInto('service_environment_configs')
    .values({
      id: 'legacy-config',
      service_id: 'service',
      environment_id: 'env',
      target_id: 'legacy-target',
      created_at: now,
      updated_at: now,
    })
    .execute();

  assert.ifError((await migrator.migrateTo('003_pipeline_webhooks')).error);
  await db
    .insertInto('pipelines')
    .values({
      id: 'ci',
      project_id: 'project',
      service_id: 'service',
      name: 'CI',
      created_at: now,
      updated_at: now,
    })
    .execute();
  await db
    .insertInto('pipeline_versions')
    .values({
      id: 'v1',
      pipeline_id: 'ci',
      version: 1,
      definition_json: '{}',
      created_by: 'existing-user',
      created_at: now,
    })
    .execute();
  await db
    .insertInto('tasks')
    .values({
      id: 'push',
      task_type: 'PIPELINE',
      payload_json: '{}',
      created_by: 'existing-user',
      status: 'SUCCESS',
      created_at: now,
      updated_at: now,
    })
    .execute();
  await db
    .insertInto('pipeline_runs')
    .values({
      id: 'run1',
      pipeline_id: 'ci',
      task_id: 'push',
      pipeline_version_id: 'v1',
      project_id: 'project',
      service_id: 'service',
      environment_id: 'env',
      target_id: 'legacy-target',
      git_ref: 'refs/heads/release/test',
      commit_sha: 'a'.repeat(40),
      build_location_snapshot: 'MANAGER',
      artifact_type_snapshot: 'FILE',
      trigger_type: 'WEBHOOK',
      created_at: now,
    })
    .execute();
  await db
    .insertInto('credentials')
    .values({
      id: 'key',
      name: 'hook',
      type: 'CUSTOM_SECRET',
      ciphertext: 'fixture',
      nonce: 'fixture',
      auth_tag: 'fixture',
      created_by: 'existing-user',
      created_at: now,
      updated_at: now,
    })
    .execute();
  await db
    .insertInto('pipeline_webhooks')
    .values({
      pipeline_id: 'ci',
      pipeline_version: 1,
      environment_id: 'env',
      target_id: 'legacy-target',
      secret_credential_id: 'key',
      created_by: 'existing-user',
      branch: 'release/test',
      repository_key: 'https://example.test/ci',
      configuration_hash: 'fixture',
      created_at: now,
      updated_at: now,
    })
    .execute();
  const upgrade = await migrator.migrateTo('017_linux_monitoring');
  assert.ifError(upgrade.error);
  await sql`insert into service_environment_variables (id, config_id, key, value_text)
    values ('legacy-variable', 'legacy-config', 'LEGACY_VALUE', 'kept')`.execute(db);
  const graphUpgrade = await migrator.migrateTo('041_execution_flow_workspace');
  assert.ifError(graphUpgrade.error);
  assert.equal(
    (await tables()).some(({ name }) => name === 'project_dependencies'),
    false,
  );
  assert.deepEqual(await db.selectFrom('projects').select('id').orderBy('id').execute(), [
    { id: 'legacy-dependent-project' },
    { id: 'project' },
  ]);
  assert.deepEqual(
    await db
      .selectFrom('service_environment_variables')
      .select(['service_id', 'environment_id', 'key', 'value_text'])
      .where('id', '=', 'legacy-variable')
      .executeTakeFirstOrThrow(),
    { service_id: 'service', environment_id: 'env', key: 'LEGACY_VALUE', value_text: 'kept' },
  );
  assert.deepEqual(await db.selectFrom('execution_graphs').select('id').execute(), []);
  const graph = await db
    .insertInto('execution_graphs')
    .values({
      id: 'graph',
      project_id: 'project',
      revision: 1,
      draft_json: initialGraphDraft,
      created_at: now,
      updated_at: now,
    })
    .returningAll()
    .executeTakeFirstOrThrow();
  assert.equal(graph.published_version, null);
  assert.equal(graph.revision, 1);
  assert.deepEqual(
    JSON.parse(graph.draft_json).flows[0].nodes.map((node: { type: string }) => node.type),
    ['START', 'END'],
  );
  await assert.rejects(
    db
      .insertInto('execution_graphs')
      .values({ ...graph, id: 'duplicate-graph' })
      .execute(),
  );
  const unpublished = {
    id: 'run-unpublished',
    project_id: 'project',
    graph_id: graph.id,
    version: 1,
    flow_id: 'main',
    flow_name: 'main',
    created_by: 'existing-user',
    idempotency_key: 'request',
    request_hash: 'request-hash',
    configuration_hash: 'configuration-hash',
    inputs_json: '{}',
    status: 'SUCCESS',
    created_at: now,
  };
  await assert.rejects(db.insertInto('execution_flow_runs').values(unpublished).execute());
  await db
    .insertInto('execution_graph_versions')
    .values({
      id: 'graph-version-1',
      graph_id: graph.id,
      version: 1,
      source_revision: 1,
      definition_json: graph.draft_json,
      created_by: 'existing-user',
      created_at: now,
    })
    .execute();
  await db
    .insertInto('execution_flow_runs')
    .values({ ...unpublished, id: 'run-published' })
    .execute();
  await db
    .insertInto('execution_flow_runs')
    .values({
      ...unpublished,
      id: 'nested-run',
      parent_run_id: 'run-published',
      idempotency_key: 'nested',
    })
    .execute();
  await db
    .insertInto('execution_node_runs')
    .values({
      id: 'call',
      run_id: 'run-published',
      node_id: 'call',
      node_type: 'FLOW_CALL',
      name: 'Call',
      position: 1,
      status: 'SUCCESS',
      log: '',
      child_run_id: 'nested-run',
    })
    .execute();
  await assert.rejects(
    db.deleteFrom('execution_flow_runs').where('id', '=', 'nested-run').execute(),
  );
  await assert.rejects(
    db
      .insertInto('execution_flow_runs')
      .values({ ...unpublished, id: 'duplicate-request' })
      .execute(),
  );
  await assert.rejects(
    db.deleteFrom('execution_graph_versions').where('id', '=', 'graph-version-1').execute(),
  );
  assert.deepEqual(
    await db
      .selectFrom('pipeline_webhooks')
      .select(['follow_mode', 'confirmed_mode'])
      .executeTakeFirstOrThrow(),
    { follow_mode: 0, confirmed_mode: 'BUILD_ONLY' },
  );
  assert.deepEqual(
    await db
      .selectFrom('pipeline_trigger_history')
      .select(['task_id', 'branch', 'mode', 'status'])
      .executeTakeFirstOrThrow(),
    { task_id: 'push', branch: 'release/test', mode: 'BUILD_ONLY', status: 'QUEUED' },
  );
  const config = await db
    .selectFrom('service_environment_configs')
    .select(['target_id', 'target_selection_json'])
    .where('id', '=', 'legacy-config')
    .executeTakeFirstOrThrow();
  assert.equal(config.target_id, 'legacy-target');
  assert.deepEqual(JSON.parse(config.target_selection_json!), {
    serverIds: ['two', 'one'],
    groupIds: [],
    strategy: 'SEQUENTIAL',
    maxParallel: 2,
    failurePolicy: 'STOP',
  });
  assert.ok(
    upgrade.results?.some((migration) => migration.migrationName === '004_artifact_archives'),
  );
  assert.deepEqual(
    await db
      .selectFrom('users')
      .select(['role', 'password_hash', 'created_at', 'must_change_password'])
      .where('id', '=', 'existing-user')
      .executeTakeFirstOrThrow(),
    { role: 'ADMIN', password_hash: 'test-hash', created_at: now, must_change_password: 0 },
  );
  assert.deepEqual(
    await db
      .selectFrom('artifacts')
      .select(['archive_key', 'storage_key', 'size_bytes', 'compose_yaml', 'compose_checksum'])
      .where('id', '=', 'artifact')
      .executeTakeFirstOrThrow(),
    {
      archive_key: null,
      storage_key: 'historical.tar.gz',
      size_bytes: artifactBytes,
      compose_yaml: null,
      compose_checksum: null,
    },
  );
  assert.deepEqual(
    await db
      .selectFrom('command_template_versions')
      .select(['template_id', 'version', 'command_text', 'created_at'])
      .executeTakeFirstOrThrow(),
    {
      template_id: 'existing-template',
      version: 1,
      command_text: 'uname -a',
      created_at: now,
    },
  );
  await assert.rejects(
    db.updateTable('users').set({ must_change_password: 2 }).execute(),
    /check constraint/i,
  );

  await sql`insert into views (id, name, created_by, is_default, created_at)
    values ('legacy-view', 'Legacy view', 'existing-user', 1, ${now})`.execute(db);
  await sql`insert into view_projects (view_id, project_id, sort_order)
    values ('legacy-view', 'project', 0)`.execute(db);
  const address = {
    id: 'active-service-link',
    service_id: 'service',
    name: 'Application',
    url: 'https://example.test/application',
    position: 0,
  };
  await db.insertInto('service_addresses').values(address).execute();
  await db
    .insertInto('credentials')
    .values({
      id: 'ai-key',
      name: 'AI fixture',
      type: 'API_KEY',
      ciphertext: 'fixture',
      nonce: 'fixture',
      auth_tag: 'fixture',
      created_by: 'existing-user',
      created_at: now,
      updated_at: now,
    })
    .execute();
  await db
    .insertInto('ai_providers')
    .values(
      ['earlier-provider', 'chat-provider', 'unconfigured-provider'].map((id, index) => ({
        id,
        name: id,
        base_url: 'https://example.test/v1',
        model: 'demo',
        credential_id: index < 2 ? 'ai-key' : null,
        created_at: now + index,
        enabled: 1,
      })),
    )
    .execute();
  await db
    .insertInto('system_settings')
    .values({
      key: 'ai:model-routes',
      value_json: JSON.stringify({ chat: 'chat-provider' }),
      updated_at: now,
    })
    .execute();
  await db
    .insertInto('ai_conversations')
    .values({
      id: 'existing-conversation',
      user_id: 'existing-user',
      title: 'Previous chat',
      created_at: now,
      updated_at: now,
    })
    .execute();
  await db
    .insertInto('ai_action_proposals')
    .values({
      id: 'existing-proposal',
      created_by: 'existing-user',
      action_type: 'execute_command',
      payload_json: JSON.stringify({ conversationId: 'existing-conversation' }),
      preview_json: '{}',
      risk_level: 'UNKNOWN',
      expires_at: now,
      created_at: now,
    })
    .execute();
  // Reproduce the migration history of a deployed 086 installation before updating its code.
  const previousRelease = new Migrator({
    db,
    migrationTableSchema: schema,
    provider: {
      getMigrations: async () =>
        Object.fromEntries(
          Object.entries(await migrationProvider.getMigrations()).filter(
            ([name]) =>
              name <= '086_server_docker_socket' && !name.endsWith('_container_recreations'),
          ),
        ),
    },
  });
  const cleanup = await previousRelease.migrateToLatest();
  assert.ifError(cleanup.error);
  assert.deepEqual(
    await db
      .selectFrom('ai_conversations')
      .select(['title', 'permission_mode', 'resources_json'])
      .where('id', '=', 'existing-conversation')
      .executeTakeFirst(),
    { title: 'Previous chat', permission_mode: 'READ_ONLY', resources_json: '[]' },
  );
  assert.equal(
    (
      await db
        .selectFrom('ai_action_proposals')
        .select('conversation_id')
        .where('id', '=', 'existing-proposal')
        .executeTakeFirstOrThrow()
    ).conversation_id,
    'existing-conversation',
  );
  assert.ok(
    cleanup.results?.some(
      ({ migrationName, status }) =>
        migrationName === '042_remove_project_views' && status === 'Success',
    ),
  );
  assert.equal(
    (await tables()).some(({ name }) => name === 'views' || name === 'view_projects'),
    false,
  );
  assert.deepEqual(await db.selectFrom('service_addresses').selectAll().execute(), [
    { ...address, binding_server_id: null, binding_json: null },
  ]);
  assert.deepEqual(
    await db.selectFrom('services').select(['id', 'runtime_name', 'log_settings_json']).execute(),
    [
      {
        id: 'service',
        runtime_name: 'existing.existing',
        log_settings_json: '{"enabled":false,"mode":"DOCKER","serverIds":[]}',
      },
    ],
  );
  assert.deepEqual(
    await db.selectFrom('ai_providers').select(['id', 'enabled']).orderBy('created_at').execute(),
    [
      { id: 'earlier-provider', enabled: 0 },
      { id: 'chat-provider', enabled: 1 },
      { id: 'unconfigured-provider', enabled: 0 },
    ],
  );
  assert.equal(
    await db
      .selectFrom('system_settings')
      .select('key')
      .where('key', '=', 'ai:model-routes')
      .executeTakeFirst(),
    undefined,
  );
  await assert.rejects(
    db
      .updateTable('ai_providers')
      .set({ enabled: 1 })
      .where('id', '=', 'earlier-provider')
      .execute(),
    /unique|duplicate/i,
  );
  assert.deepEqual(
    await db.selectFrom('execution_flow_runs').select('id').orderBy('id').execute(),
    [{ id: 'nested-run' }, { id: 'run-published' }],
  );

  assert.equal(cleanup.results?.at(-1)?.migrationName, '086_server_docker_socket');
  assert.equal(
    (await tables()).some(({ name }) => name === 'container_recreations'),
    false,
  );
  const externalJob = {
    id: 'existing-job',
    service_id: 'service',
    name: 'Nightly backup',
    cron: '0 1 * * *',
    zone: 'UTC',
    grace: 300,
    digest: null,
    enabled: 1,
    next_due: now,
    wake_at: now,
    last_received: null,
    last_success: null,
  };
  await db.insertInto('external_jobs').values(externalJob).execute();
  const recreationUpgrade = await migrator.migrateToLatest();
  assert.ifError(recreationUpgrade.error);
  assert.deepEqual(recreationUpgrade.results?.[0], {
    migrationName: '087_container_recreations',
    direction: 'Up',
    status: 'Success',
  });
  const repeat = await migrator.migrateToLatest();
  assert.ifError(repeat.error);
  assert.deepEqual(repeat.results, []);
  assert.deepEqual(await db.selectFrom('external_jobs').selectAll().execute(), [externalJob]);
  assert.deepEqual(await db.selectFrom('container_recreations').select('id').execute(), []);
  assert.deepEqual(await db.selectFrom('execution_graphs').selectAll().execute(), [graph]);
  await db
    .insertInto('tasks')
    .values(
      ['DEPLOY_ARTIFACT', 'DEPLOY'].map((mode) => ({
        id: mode,
        task_type: 'PIPELINE',
        payload_json: JSON.stringify({ pipeline: { mode } }),
        created_by: 'existing-user',
        created_at: now,
        updated_at: now,
      })),
    )
    .execute();
  assert.ifError((await migrator.migrateTo('047_service_address_bindings')).error);
  const schedule = {
    id: 'schedule',
    name: 'Existing template schedule',
    owner_id: 'existing-user',
    kind: 'COMMAND_TEMPLATE',
    source_id: 'existing-template',
    source_version: 1,
    config_json: '{}',
    approved_targets_json: '[]',
    status: 'ENABLED',
    next_run_at: now + 60_000,
    created_at: now,
    updated_at: now,
  };
  await db
    .insertInto('operation_schedules')
    .values([schedule, { ...schedule, id: 'plan-schedule', kind: 'OPERATION_PLAN' }])
    .execute();
  const occurrence = {
    id: 'run',
    schedule_id: 'schedule',
    scheduled_at: now,
    triggered_at: now,
    status: 'SKIPPED',
    snapshot_json: '{}',
  };
  await db.insertInto('operation_schedule_runs').values(occurrence).execute();
  await assert.rejects(
    db
      .insertInto('operation_schedule_runs')
      .values({ ...occurrence, id: 'duplicate' })
      .execute(),
  );
  await db
    .insertInto('operation_schedule_runs')
    .values({
      ...occurrence,
      id: 'pending-template-confirmation',
      status: 'AWAITING_CONFIRMATION',
      scheduled_at: now + 60_000,
      confirmation_expires_at: now + 120_000,
    })
    .execute();
  assert.ifError((await migrator.migrateTo('063_audit_history_order')).error);
  const legacyLogs = { enabled: true, mode: 'DOCKER', serverIds: ['one'] };
  await db
    .updateTable('services')
    .set({ log_settings_json: JSON.stringify(legacyLogs) })
    .where('id', '=', 'service')
    .execute();
  await sql`insert into service_log_sources(id,project_id,service_id,server_id,type,enabled,read_from,next_at,lease_until)
    values ('old-source','project','service','one','DOCKER',1,0,0,0),
      ('retired-source','project','service','two','SYSTEMD',0,0,0,0)`.execute(db);
  const oldEntry = {
    id: 'old-entry',
    source_id: 'old-source',
    instance_id: 'container',
    instance_name: 'first-container',
    at: now,
    stream: 'combined' as const,
    message: 'preserved across upgrade',
  };
  await db.insertInto('service_log_entries').values(oldEntry).execute();
  await db
    .insertInto('service_log_streams')
    .values({
      source_id: 'old-source',
      instance_id: 'container',
      cursor: 'historical cursor',
      updated_at: now,
    })
    .execute();
  assert.ifError((await migrator.migrateToLatest()).error);
  const source = await db
    .selectFrom('service_log_sources')
    .selectAll()
    .where('id', '=', 'old-source')
    .executeTakeFirstOrThrow();
  assert.equal(source.monitor_id, 'service');
  assert.equal(source.monitor_enabled, 1);
  assert.equal(source.alerts_enabled, 1);
  assert.equal(source.removed_at, null);
  assert.ok(
    (
      await db
        .selectFrom('service_log_sources')
        .select('removed_at')
        .where('id', '=', 'retired-source')
        .executeTakeFirstOrThrow()
    ).removed_at,
  );
  assert.equal(
    (
      await db
        .selectFrom('service_log_streams')
        .select('cursor')
        .where('source_id', '=', 'old-source')
        .executeTakeFirstOrThrow()
    ).cursor,
    'historical cursor',
  );
  assert.deepEqual(
    await db
      .selectFrom('service_log_entries')
      .selectAll()
      .where('id', '=', 'old-entry')
      .executeTakeFirstOrThrow(),
    oldEntry,
  );
  const migrated = JSON.parse(
    (
      await db
        .selectFrom('services')
        .select('log_settings_json')
        .where('id', '=', 'service')
        .executeTakeFirstOrThrow()
    ).log_settings_json,
  );
  assert.deepEqual(migrated.locations, [
    {
      id: 'old-source',
      serverId: 'one',
      type: 'DOCKER',
      selector: { kind: 'RUNTIME_NAME' },
      logsEnabled: true,
      monitorEnabled: true,
      alertsEnabled: true,
    },
  ]);
  assert.ifError((await migrator.migrateTo('063_audit_history_order')).error);
  assert.deepEqual(
    await db
      .selectFrom('service_log_entries')
      .selectAll()
      .where('id', '=', 'old-entry')
      .executeTakeFirstOrThrow(),
    oldEntry,
  );
  assert.ifError((await migrator.migrateToLatest()).error);
  const retired = await db
    .selectFrom('operation_schedules')
    .select(['status', 'next_run_at', 'status_reason'])
    .where('id', '=', schedule.id)
    .executeTakeFirstOrThrow();
  assert.equal(retired.status, 'DISABLED');
  assert.equal(retired.next_run_at, null);
  assert.match(retired.status_reason ?? '', /命令模板已停用/);
  const untouchedPlan = await db
    .selectFrom('operation_schedules')
    .select('status')
    .where('id', '=', 'plan-schedule')
    .executeTakeFirstOrThrow();
  assert.equal(untouchedPlan.status, 'ENABLED');
  const retiredRuns = await db
    .selectFrom('operation_schedule_runs')
    .select(['id', 'status', 'confirmation_expires_at'])
    .where('schedule_id', '=', schedule.id)
    .orderBy('id')
    .execute();
  assert.deepEqual(retiredRuns, [
    { id: 'pending-template-confirmation', status: 'SKIPPED', confirmation_expires_at: null },
    { id: 'run', status: 'SKIPPED', confirmation_expires_at: null },
  ]);
  const event = {
    id: 'event',
    task_id: 'DEPLOY',
    project_id: 'project',
    stage: 'DEPLOY',
    level: 'NORMAL',
    status: 'SUCCESS',
    summary_json: '{}',
    created_at: now,
  };
  await db.insertInto('notification_events').values(event).execute();
  await assert.rejects(
    db
      .insertInto('notification_events')
      .values({ ...event, id: 'duplicate' })
      .execute(),
  );
  await db
    .insertInto('environments')
    .values({
      id: 'independent-env',
      project_id: 'project',
      slug: 'independent',
      name: 'Variables only',
      created_at: now,
      updated_at: now,
    })
    .execute();
  await db
    .insertInto('service_environment_variables')
    .values({
      id: 'independent-variable',
      service_id: 'service',
      environment_id: 'independent-env',
      key: 'INDEPENDENT_VALUE',
      value_text: 'kept',
      description: 'Preserve during rollback',
    })
    .execute();
  assert.ifError((await migrator.migrateTo('023_project_resource_lifecycle')).error);
  assert.deepEqual(
    (
      await sql`select v.id, c.environment_id, v.description
    from service_environment_variables v join service_environment_configs c on c.id = v.config_id
    where v.id = 'independent-variable'`.execute(db)
    ).rows,
    [
      {
        id: 'independent-variable',
        environment_id: 'independent-env',
        description: 'Preserve during rollback',
      },
    ],
  );
  const graphRollback = await migrator.migrateTo('017_linux_monitoring');
  assert.ifError(graphRollback.error);
  await assert.rejects(db.selectFrom('execution_graphs').select('id').execute());
  assert.equal(
    (await db.selectFrom('pipeline_runs').select('id').executeTakeFirstOrThrow()).id,
    'run1',
  );
  const rollback = await migrator.migrateTo('001_initial');
  assert.ifError(rollback.error);
  assert.deepEqual((await sql`select id from project_dependencies`.execute(db)).rows, []);
  assert.deepEqual((await sql`select id from views`.execute(db)).rows, []);
  assert.deepEqual((await sql`select view_id from view_projects`.execute(db)).rows, []);
  assert.deepEqual(await db.selectFrom('tasks').select(['id', 'status']).orderBy('id').execute(), [
    { id: 'DEPLOY', status: 'PENDING' },
    { id: 'DEPLOY_ARTIFACT', status: 'CANCELLED' },
    { id: 'push', status: 'SUCCESS' },
  ]);
  await assert.rejects(db.selectFrom('pipeline_webhooks').select('pipeline_id').execute());
  await assert.rejects(db.selectFrom('users').select('must_change_password').execute());
  await assert.rejects(db.selectFrom('artifacts').select('archive_key').execute());
  await assert.rejects(db.selectFrom('artifacts').select('compose_yaml').execute());
  await assert.rejects(db.selectFrom('command_template_versions').select('id').execute());
  await assert.rejects(db.selectFrom('operation_schedules').select('id').execute());
  await assert.rejects(db.selectFrom('notification_events').select('id').execute());
  assert.deepEqual(
    await db
      .selectFrom('artifacts')
      .select(['storage_key', 'size_bytes'])
      .executeTakeFirstOrThrow(),
    { storage_key: 'historical.tar.gz', size_bytes: artifactBytes },
  );

  const upgradeAgain = await migrator.migrateToLatest();
  assert.ifError(upgradeAgain.error);
  assert.equal(
    (await db.selectFrom('users').select('must_change_password').executeTakeFirstOrThrow())
      .must_change_password,
    0,
  );
  const removeAll = await migrator.migrateTo(NO_MIGRATIONS);
  assert.ifError(removeAll.error);
  await assert.rejects(db.selectFrom('users').select('id').execute());
}

test('SQLite migrations upgrade and downgrade a populated installation', async (t) => {
  const sqlite = new BetterSqlite3(':memory:');
  sqlite.pragma('foreign_keys = ON');
  const db = new Kysely<Database>({ dialect: new SqliteDialect({ database: sqlite }) });
  t.after(() => db.destroy());
  await verifyUpgrade(db, new Migrator({ db, provider: migrationProvider }));
  assert.deepEqual((await sql`pragma foreign_key_check`.execute(db)).rows, []);
});

test('SQLite rolls back schema and migration bookkeeping after a partial failure', async (t) => {
  const db = new Kysely<Database>({
    dialect: new SqliteDialect({ database: new BetterSqlite3(':memory:') }),
  });
  t.after(() => db.destroy());
  await assert.rejects(
    migrateSqlite(db, {
      getMigrations: async () => ({
        broken: {
          async up(connection) {
            await connection.schema.createTable('partial_table').addColumn('id', 'text').execute();
            throw new Error('fixture migration failure');
          },
        },
      }),
    }),
    /fixture migration failure/,
  );
  assert.deepEqual(await db.introspection.getTables({ withInternalKyselyTables: true }), []);
  await migrateSqlite(db, migrationProvider);
  assert.ok((await db.introspection.getTables()).some((table) => table.name === 'artifacts'));
});

test(
  'PostgreSQL migrations isolate search paths and upgrade and downgrade existing rows',
  {
    skip: !postgresTestUrl,
  },
  async () => {
    await withIsolatedPostgres(postgresTestUrl!, async (existingUrl) => {
      const existing = createPostgresService(existingUrl);
      try {
        await existing.onModuleInit();
        await withIsolatedPostgres(postgresTestUrl!, async (connectionString, schema) => {
          const database = createPostgresService(connectionString);
          try {
            const migrator = new Migrator({
              db: database.db,
              provider: migrationProvider,
              migrationTableSchema: schema,
            });
            await verifyUpgrade(database.db, migrator, schema);
            await database.onModuleInit();
            assert.deepEqual(await database.db.selectFrom('users').select('id').execute(), []);
            assert.equal(
              (await sql<{ name: string }>`select current_schema() as name`.execute(database.db))
                .rows[0].name,
              schema,
            );
          } finally {
            await database.onApplicationShutdown();
          }
        });
        assert.deepEqual(await existing.db.selectFrom('users').select('id').execute(), []);
      } finally {
        await existing.onApplicationShutdown();
      }
    });
  },
);
