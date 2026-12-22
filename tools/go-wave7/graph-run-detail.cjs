const assert = require('node:assert/strict');
const { execFileSync, spawn } = require('node:child_process');
const { randomBytes, randomUUID: uuid } = require('node:crypto');
const { once } = require('node:events');
const { mkdtemp, rm } = require('node:fs/promises');
const { tmpdir } = require('node:os');
const { join } = require('node:path');
const { setTimeout: delay } = require('node:timers/promises');

const json = JSON.stringify;
const marker = 'private-fixture-' + uuid();

// Keep the persisted snapshots independent of the current editor, which no
// longer creates some of the legacy delivery and operation-plan fields.
async function seed(db, project, actor) {
  const add = (table, row) => db.insertInto(table).values(row).execute();
  const graph = await db
    .selectFrom('execution_graphs')
    .select('id')
    .where('project_id', '=', project)
    .executeTakeFirstOrThrow();
  const stamp = { created_at: 100, updated_at: 100 };
  const owner = { created_by: actor, created_at: 100 };
  const current = uuid(),
    legacy = uuid(),
    plan = uuid(),
    revision = uuid();
  const start = {
    id: 'start',
    name: '启动',
    type: 'START',
    inputs: [
      { id: 'branch', type: 'STRING' },
      { id: 'token', type: 'CREDENTIAL' },
      { id: 'env', type: 'VARIABLES' },
      { id: 'message', type: 'STRING' },
    ],
  };
  const end = { id: 'end', name: '结束', type: 'END' };
  const build = { id: 'build', name: '构建', type: 'BUILD' };
  const deploy = { id: 'deploy', name: '发布', type: 'DEPLOY_ARTIFACT' };
  await add('operation_plans', { id: plan, name: '历史计划', ...stamp, ...owner });
  await add('operation_plan_versions', {
    id: revision,
    plan_id: plan,
    version: 2,
    definition_json: '{}',
    ...owner,
  });
  async function freeze(id, version, flow, snapshot, extra) {
    await add('execution_graph_versions', {
      id: uuid(),
      graph_id: graph.id,
      version,
      source_revision: version,
      ...owner,
      definition_json: json({ flows: [flow] }),
      operation_plan_version_id: version === 1 ? revision : null,
    });
    await add('execution_flow_runs', {
      id,
      project_id: project,
      graph_id: graph.id,
      version,
      flow_id: flow.id,
      flow_name: flow.name,
      ...owner,
      idempotency_key: id,
      request_hash: 'hash',
      configuration_hash: 'hash',
      inputs_json: json(snapshot),
      ...extra,
    });
    return (position, status, details = {}) => {
      const node = flow.nodes[position];
      return add('execution_node_runs', {
        id: uuid(),
        run_id: id,
        node_id: node.id,
        name: node.name,
        node_type: node.type,
        position,
        status,
        log: '节点摘要',
        ...details,
      });
    };
  }
  const inputs = {
    parameters: {
      branch: 'main',
      token: marker,
      env: { key: marker },
      unknown: marker,
      message: 'api_key=' + marker + ' hidden',
    },
  };
  const node = await freeze(
    legacy,
    1,
    { id: 'old', name: '回滚记录', nodes: [start, build, deploy, end] },
    {
      inputs,
      parameterSources: { branch: { kind: 'INPUT' } },
      checkoutProvenance: { build: { versionSource: 'REPOSITORY_DEFAULT' } },
    },
    { status: 'WAITING' },
  );
  const built = uuid(),
    pending = uuid(),
    target = uuid(),
    artifact = uuid(),
    image = uuid();
  const key = { key: 'ENV', source: 'FILE', isSecret: false };
  await add('tasks', {
    id: built,
    task_type: 'PIPELINE',
    ...owner,
    ...stamp,
    started_at: 110,
    status: 'SUCCESS',
    payload_json: json({
      pipeline: { graph: { nodeEnvironmentSources: [{ ...key, source: 'NODE' }] } },
    }),
  });
  await add('tasks', {
    id: pending,
    task_type: 'PIPELINE',
    ...owner,
    ...stamp,
    status: 'PENDING',
    available_at: Number.MAX_SAFE_INTEGER,
    payload_json: json({ private: marker }),
  });
  await add('task_targets', {
    id: target,
    task_id: pending,
    server_name_snapshot: 'target',
    host_snapshot: marker,
    error_summary: 'access_token=' + marker,
    status: 'PENDING',
  });
  for (const status of ['CURRENT', 'PREVIOUS']) {
    // Equal timestamps exercise the secondary ordering by audit row ID.
    await add('audit_logs', {
      id: status === 'CURRENT' ? 'b' : 'a',
      actor_type: 'USER',
      user_id: actor,
      action: 'execution-flow.release.inspected',
      resource_type: 'execution-release-target',
      resource_id: target,
      created_at: 103,
      details_json: json({ inspection: { status, canReplan: false }, private: marker }),
    });
  }
  const binding = {
    artifactFromNodeId: build.id,
    artifactIds: [artifact],
    commitSha: 'a'.repeat(40),
  };
  const common = {
    flowId: 'old',
    pipelineId: uuid(),
    pipelineVersion: 1,
    pipelineHash: marker,
    artifactIds: [],
  };
  await node(0, 'SUCCESS');
  await node(1, 'SKIPPED', {
    task_id: built,
    started_at: 106,
    evidence_json: json({ snapshotTaskId: uuid(), outputFields: [], inputs: [], private: marker }),
    dispatch_json: json({
      ...common,
      nodeId: build.id,
      environmentFile: {
        variables: [key, { ...key, key: 'VEYOPS_RESERVED' }, { ...key, key: 'TARGET' }],
        pin: marker,
      },
      configuration: {
        variables: [{ key: 'ENV', source: 'PROJECT', sensitive: true }],
        private: marker,
      },
      buildEnvironment: { sources: [{ key: 'FALLBACK', source: 'NODE' }] },
    }),
  });
  await node(2, 'RUNNING', {
    task_id: pending,
    dispatch_json: json({
      ...common,
      ...binding,
      nodeId: deploy.id,
      serviceUnscoped: true,
      profile: { delivery: { method: 'FILE', artifactPath: 'dist' }, private: marker },
      targetInputs: { value: marker },
      artifactBinding: { private: marker },
      alternatives: [{ ...binding, private: marker }],
    }),
  });
  await node(3, 'PENDING');

  const definition = uuid(),
    service = uuid(),
    server = uuid();
  const simple = await freeze(
    current,
    2,
    { id: 'fresh', name: '构建并发布', model: 'FLOW_V2', nodes: [start, build, deploy, end] },
    {
      inputs,
      trigger: { triggeredAt: 99 },
      environmentSet: { name: '生产' },
      simplified: {
        placement: { location: 'TARGET', target: { id: server, name: 'target', private: marker } },
        sources: [
          {
            id: 'source',
            directory: './repo',
            source: { repositoryId: uuid(), commitSha: 'a'.repeat(40), access: marker },
          },
        ],
        environment: { variables: { PASSWORD: marker } },
        workspaceSource: {
          kind: 'HISTORICAL',
          createdAt: 98,
          sizeBytes: null,
          runId: legacy,
          artifactId: artifact,
          fingerprint: marker,
          sources: [],
        },
        environmentEntries: [{ kind: 'VARIABLE', key: 'PASSWORD', isSecret: true }],
        finish: {
          workspaceRetention: 'ALWAYS_CLEAN',
          images: [{ id: 'web', name: 'web', source: 'BUILT_IN' }],
        },
        artifactInputs: [
          {
            key: 'web',
            kind: 'DOCKER_IMAGE',
            source: 'FIXED',
            name: 'Web',
            artifactDefinitionId: definition,
            sourceRunId: legacy,
            artifactId: artifact,
            private: marker,
          },
        ],
        release: {
          nodeId: deploy.id,
          serviceId: service,
          serverIds: [server],
          profile: { artifactDefinitionId: definition, private: marker },
          method: 'COMPOSE',
          images: [{ id: 'web', name: 'web' }],
          path: '.',
        },
      },
    },
    {
      status: 'SUCCESS',
      trigger_type: 'CRON',
      workspace_path: '/run/work',
      workspace_cleaned_at: 200,
      finished_at: 170,
    },
  );
  const batch = uuid();
  await add('release_batches', {
    id: batch,
    project_id: project,
    inputs_json: '{}',
    created_at: 100,
  });
  await add('release_batch_members', {
    batch_id: batch,
    run_id: current,
    server_id: server,
    attempt: 1,
  });
  await simple(0, 'SUCCESS');
  await simple(1, 'SUCCESS');
  await simple(2, 'SUCCESS', {
    output_json: json({ release: { targets: [{ artifactInstanceId: image }] } }),
  });
  await simple(3, 'SUCCESS', { output_json: json({ version: 'v1' }) });
  await add('services', { id: service, name: 'Web', slug: 'web', project_id: project, ...stamp });
  await add('project_artifact_definitions', {
    id: definition,
    project_id: project,
    kind: 'DOCKER_IMAGE',
    name: '镜像',
    slug: 'image',
    description: '',
    ...stamp,
  });
  await add('artifacts', {
    id: image,
    project_id: project,
    service_id: service,
    artifact_type: 'DOCKER_IMAGE',
    storage_type: 'REMOTE_IMAGE',
    storage_key: 'web:v1',
    artifact_name: 'web',
    artifact_kind: 'DOCKER_IMAGE',
    artifact_definition_id: definition,
    graph_run_id: current,
    lifecycle_state: 'DELETED',
    created_at: 150,
  });
  await add('artifacts', {
    id: uuid(),
    project_id: project,
    service_id: service,
    artifact_type: 'FILE',
    storage_type: 'LOCAL_FILE',
    storage_key: marker,
    artifact_name: 'bundle',
    artifact_kind: 'FILE',
    temporary_root_id: current,
    graph_run_id: current,
    created_at: 149,
  });
  return [legacy, current];
}

async function check(binary) {
  require('@nestjs/common').Logger.overrideLogger(false);
  const { createApp } = require('../../apps/api/dist/bootstrap');
  const { DatabaseService } = require('../../apps/api/dist/core/database/database.service');
  const app = await createApp();
  let origin, cookie;
  const probes = [];
  async function request(path, body, session = cookie, status = 200) {
    const response = await fetch(origin + '/api/v1' + path, {
      method: body ? 'POST' : 'GET',
      headers: { cookie: session ?? '', origin, 'content-type': 'application/json' },
      body: json(body),
      signal: AbortSignal.timeout(5000),
    });
    assert.equal(response.status, status, path + ' returned ' + response.status);
    const result = await response.json();
    assert.ok(!json(result).includes(marker), 'Private snapshot field returned by ' + path);
    if (path === '/auth/login') return response.headers.getSetCookie()[0].split(';')[0];
    return result;
  }
  async function capture(path, session, status) {
    const result = await request(path, undefined, session, status);
    probes.push({ path, session, status, result });
    return result.data;
  }
  try {
    await app.listen(0, '127.0.0.1');
    origin = await app.getUrl();
    cookie = await request(
      '/auth/login',
      { username: 'root', password: process.env.ADMIN_PASSWORD },
      '',
      201,
    );
    await request('/auth/dismiss-password-reminder', {});
    const {
      data: { id: actor },
    } = await request('/auth/me');
    const {
      data: { id: project },
    } = await request('/projects', { name: 'Run parity', slug: 'run-parity' }, cookie, 201);
    const [oldID, newID] = await app
      .get(DatabaseService)
      .db.transaction()
      .execute((tx) => seed(tx, project, actor));
    const path = (id, pid = project) => '/projects/' + pid + '/execution-graph/runs/' + id;
    const legacy = await capture(path(oldID), cookie, 200);
    const current = await capture(path(newID), cookie, 200);

    // A viewer can inspect both formats after changing the initial password.
    // The password change invalidates the first session on both hosts.
    const username = 'detail-reader',
      password = uuid(),
      next = uuid();
    await request('/users', { username, role: 'VIEWER', password }, cookie, 201);
    const first = await request('/auth/login', { username, password }, '', 201);
    await request('/auth/change-password', { currentPassword: password, newPassword: next }, first);
    const viewer = await request('/auth/login', { username, password: next }, '', 201);
    await capture(path(oldID), '', 401);
    await capture(path(oldID), first, 401);
    await capture(path(oldID, uuid()), viewer, 404);
    assert.deepEqual(await capture(path(oldID), viewer, 200), legacy);
    assert.deepEqual(await capture(path(newID), viewer, 200), current);

    assert.deepEqual(legacy.inputs.parameters, {
      branch: 'main',
      token: '[REDACTED]',
      message: 'api_key=[REDACTED] hidden',
    });
    assert.equal(legacy.operationPlan.version, 2);
    assert.equal(legacy.nodes[1].status, 'SKIPPED');
    assert.deepEqual(legacy.nodes[1].variableSources[0].overriddenSources, ['FILE', 'PROJECT']);
    assert.equal(legacy.nodes[2].status, 'WAITING');
    assert.equal(legacy.nodes[2].targets[0].inspection.status, 'CURRENT');
    assert.equal(current.simplified.workspaceState, 'CLEANED');
    assert.equal(current.simplified.artifacts.length, 2);
    assert.equal(current.simplified.release.artifactId, current.simplified.artifacts[1].id);
  } finally {
    await app.close();
  }

  // Stop the legacy owner before migrating its database and reusing the session.
  execFileSync(binary, ['migrate'], { stdio: 'inherit' });
  const go = spawn(binary, ['serve', '--standalone'], {
    env: {
      ...process.env,
      HOST: '127.0.0.1',
      PORT: new URL(origin).port,
      TASK_EXECUTOR: 'go',
      WORKER_ENABLED: 'true',
      VEYOPS_AI_AGENT_ENABLED: 'false',
      TS_UPSTREAM: 'invalid-upstream',
    },
    stdio: 'inherit',
  });
  const exited = once(go, 'exit');
  try {
    const deadline = Date.now() + 10000;
    for (;;) {
      assert.equal(go.exitCode, null, 'Go standalone exited before readiness');
      const ready = await fetch(origin + '/readyz/worker', {
        signal: AbortSignal.timeout(1000),
      }).catch(() => null);
      if (ready?.ok && (await ready.json()).ready) break;
      assert.ok(Date.now() < deadline, 'Go worker did not become ready');
      await delay(50);
    }
    for (const { path, session, status, result } of probes) {
      assert.deepEqual(await request(path, undefined, session, status), result, path);
    }
    console.log(
      process.env.DATABASE_CLIENT,
      'graph run details match across Nest and standalone Go',
    );
  } finally {
    const timeout = setTimeout(() => go.kill('SIGKILL'), 10000);
    try {
      go.kill();
      const [code, signal] = await exited;
      assert.ok(
        code === 0 || (process.platform === 'win32' && signal === 'SIGTERM'),
        'Unexpected exit: ' + (signal ?? code),
      );
    } finally {
      clearTimeout(timeout);
    }
  }
}

async function main(driver) {
  const binary = process.env.VEYOPS_BINARY;
  assert.ok(binary, 'Set VEYOPS_BINARY');
  assert.ok(driver === 'sqlite' || driver === 'postgres', 'Pass sqlite or postgres');
  const dir = await mkdtemp(join(tmpdir(), 'veyops-run-detail-'));
  try {
    Object.assign(process.env, {
      NODE_ENV: 'production',
      DATA_DIR: dir,
      DATABASE_PATH: join(dir, 'app.db'),
      DATABASE_CLIENT: driver,
      DATABASE_MIGRATION_OWNER: 'kysely',
      DATABASE_URL: '',
      ADMIN_PASSWORD: uuid(),
      ENCRYPTION_KEY: randomBytes(32).toString('hex'),
      WORKER_ENABLED: 'false',
      COOKIE_SECURE: 'false',
    });
    if (driver === 'sqlite') return await check(binary);
    const { withIsolatedPostgres } = require('../../apps/api/dist/tests/helpers/isolated-postgres');
    assert.ok(process.env.VEYOPS_TEST_POSTGRES_URL, 'Set VEYOPS_TEST_POSTGRES_URL');
    await withIsolatedPostgres(process.env.VEYOPS_TEST_POSTGRES_URL, async (url) => {
      process.env.DATABASE_URL = url;
      await check(binary);
    });
  } finally {
    await rm(dir, { recursive: true, force: true });
  }
}

main(process.argv[2]).catch((error) => {
  console.error(error);
  process.exitCode = 1;
});
