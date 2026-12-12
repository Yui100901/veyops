// Exercise the graph snapshot, history preview and queued worker against one real Engine.
const assert = require('node:assert/strict');
const { randomUUID } = require('node:crypto');
const { join } = require('node:path');
const { setTimeout: delay } = require('node:timers/promises');
const dist = '../../apps/api/dist/';
async function verifyLiveGraphRebuild(f) {
  const {
    app,
    db,
    engine,
    project,
    serverId,
    repositoryId,
    definitionId,
    user,
    sha,
    repo,
    temporary,
  } = f;
  const { prepareBuild } = require(dist + 'infrastructure/docker/prepare-build');
  const { buildPreparedImage } = require(dist + 'infrastructure/docker/build-image');
  const { inspectImage, tagImage, removeImage } = require(dist + 'infrastructure/docker/images');
  const { SimplifiedFlowRunService } = require(
    dist + 'modules/execution-graphs/simplified-flow-run.service',
  );
  const { ImageRebuilds } = require(dist + 'modules/image-rebuilds/rebuilds.service');
  const { TaskWorkerService } = require(dist + 'modules/tasks/task-worker.service');
  const flows = app.get(SimplifiedFlowRunService),
    rebuilds = app.get(ImageRebuilds),
    worker = app.get(TaskWorkerService);
  const serviceId = randomUUID(),
    environmentId = randomUUID(),
    graphId = randomUUID(),
    graphRun = randomUUID(),
    pipeline = randomUUID(),
    version = randomUUID(),
    taskId = randomUUID(),
    runId = randomUUID(),
    node = randomUUID(),
    set = randomUUID();
  const dates = { created_at: 1, updated_at: 1 };
  const put = (table, values) => db.insertInto(table).values(values).execute();
  await put('services', { id: serviceId, project_id: project, name: 'Web', slug: 'web', ...dates });
  await put('environments', {
    id: environmentId,
    project_id: project,
    name: 'live',
    slug: 'live',
    ...dates,
  });
  await put('execution_graphs', {
    id: graphId,
    project_id: project,
    draft_json: '{}',
    revision: 1,
    ...dates,
  });
  await put('execution_graph_versions', {
    id: randomUUID(),
    graph_id: graphId,
    version: 1,
    source_revision: 1,
    definition_json: '{}',
    created_by: user,
    created_at: 1,
  });
  await put('execution_flow_runs', {
    id: graphRun,
    project_id: project,
    graph_id: graphId,
    version: 1,
    flow_id: 'f',
    flow_name: 'live',
    created_by: user,
    idempotency_key: 'live',
    request_hash: 'h',
    configuration_hash: 'h',
    inputs_json: '{}',
    status: 'SUCCESS',
    created_at: 1,
  });
  await put('pipelines', {
    id: pipeline,
    project_id: project,
    service_id: serviceId,
    name: 'fixture',
    ...dates,
  });
  await put('pipeline_versions', {
    id: version,
    pipeline_id: pipeline,
    version: 1,
    definition_json: '{}',
    created_by: user,
    created_at: 1,
  });
  await put('tasks', {
    id: taskId,
    name: 'source',
    task_type: 'BUILD',
    payload_json: '{}',
    status: 'SUCCESS',
    created_by: user,
    ...dates,
  });
  await put('pipeline_runs', {
    id: runId,
    task_id: taskId,
    pipeline_id: pipeline,
    pipeline_version_id: version,
    project_id: project,
    service_id: serviceId,
    environment_id: environmentId,
    git_ref: 'main',
    commit_sha: sha,
    build_location_snapshot: 'TARGET',
    artifact_type_snapshot: 'DOCKER_IMAGE',
    trigger_type: 'MANUAL',
    created_at: 1,
  });
  await put('project_environment_sets', {
    id: set,
    project_id: project,
    name: 'build',
    revision: 1,
    ...dates,
  });
  const value = 'canary-' + randomUUID();
  await put('project_environment_set_variables', {
    id: randomUUID(),
    environment_set_id: set,
    key: 'APP_CHANNEL',
    value_text: value,
    is_secret: 0,
    ...dates,
  });
  const target = {
    id: serverId,
    name: 'Target',
    host: 'test.local',
    port: 22,
    username: 'runner',
    hostKeyFingerprint: 'fixture-key',
  };
  const internal = flows.nativeImageReference(graphRun, node);
  const signal = engine.signal,
    refs = new Set([internal]);
  const prepared = await prepareBuild(repo, 'Dockerfile', join(temporary, 'origin.tar'), signal);
  const image = await buildPreparedImage(engine, prepared, {
    directory: repo,
    dockerfile: 'Dockerfile',
    reference: internal,
    log: () => {},
    secrets: [],
  });
  const label = async (id) =>
    (await inspectImage(engine, id)) &&
    (await engine.json('/images/' + encodeURIComponent(id) + '/json')).Config.Labels[
      'org.veyops.test.channel'
    ];
  try {
    assert.equal(await label(image.Id), 'default');
    const plan = {
      placement: { location: 'TARGET', target },
      finish: {
        images: [
          {
            id: 'image',
            name: 'demo',
            source: 'BUILT_IN',
            buildNodeId: node,
            artifactDefinitionId: definitionId,
          },
        ],
      },
    };
    const session = {
      projectId: project,
      serviceId,
      runId,
      pipelineId: pipeline,
      pipelineVersionId: version,
      environmentId,
      commitSha: sha,
      graph: { runId: graphRun, nodeRunId: node },
      definition: { repositoryId, buildLocation: 'TARGET', artifactType: 'DOCKER_IMAGE' },
      repository: { url: 'https://git.example.test/demo.git', credentialId: null },
      artifactSources: [{ repositoryId, commitSha: sha, ref: 'refs/heads/main', path: '.' }],
    };
    const action = {
      id: taskId,
      payload: {
        pipeline: session,
        simplifiedAction: {
          stage: 'SNAPSHOT',
          plan,
          runId: graphRun,
          projectId: project,
          snapshot: {
            imageIds: ['image'],
            expectedImageIds: { [node]: image.Id },
            buildInputs: { [node]: { contextPath: '.', dockerfile: 'Dockerfile', buildArgs: [] } },
          },
        },
      },
    };
    const ctx = {
      signal,
      log: () => {},
      startTarget: async () => serverId,
      finishTarget: async (_id, status) => assert.equal(status, 'SUCCESS'),
    };
    await flows.execute(action, ctx);
    await flows.execute(action, ctx);
    const [origin, ...extra] = await db
      .selectFrom('artifacts')
      .selectAll()
      .where('graph_run_id', '=', graphRun)
      .execute();
    assert.ok(origin);
    assert.equal(extra.length, 0);
    assert.equal(origin.service_id, serviceId);
    assert.equal(origin.built_image_id, image.Id);
    assert.equal(origin.server_id, serverId);
    const source = await db
      .selectFrom('artifact_sources')
      .selectAll()
      .where('artifact_id', '=', origin.id)
      .executeTakeFirstOrThrow();
    assert.equal(source.repository_id, repositoryId);
    assert.equal(source.commit_sha, sha);
    const tag = JSON.parse(origin.physical_json).imageReference;
    refs.add(tag);
    const base = await inspectImage(engine, process.env.TEST_DOCKER_IMAGE);
    await tagImage(engine, base.Id, tag);
    const history = await app
      .get(require(dist + 'modules/image-rebuilds/rebuild-origin.service').RebuildOrigins)
      .get(project, origin.id);
    assert.equal(history.oldImageId, image.Id);
    const arg = { name: 'CHANNEL', environmentSetId: set, key: 'APP_CHANNEL' };
    const preview = await rebuilds.preview(
      project,
      { artifactId: origin.id, buildArgs: [arg] },
      user,
    );
    assert.equal(JSON.stringify(preview).includes(value), false);
    const task = await rebuilds.submit(project, preview.id, user, true);
    assert.deepEqual(await rebuilds.submit(project, preview.id, user, true), task);
    refs.add(preview.reference);
    await worker.tick();
    let done;
    for (let i = 0; i < 600; i++) {
      done = await db
        .selectFrom('tasks')
        .select(['status', 'error_summary'])
        .where('id', '=', task.taskId)
        .executeTakeFirstOrThrow();
      if (!['PENDING', 'RUNNING'].includes(done.status)) break;
      await delay(100);
    }
    assert.equal(done.status, 'SUCCESS', done.error_summary);
    const rebuilt = await db
      .selectFrom('artifacts')
      .selectAll()
      .where('rebuilt_from_artifact_id', '=', origin.id)
      .executeTakeFirstOrThrow();
    refs.add(JSON.parse(rebuilt.physical_json).imageReference);
    assert.equal(rebuilt.service_id, serviceId);
    assert.equal(rebuilt.source_commit, sha);
    assert.equal(rebuilt.rebuilt_from_image_id, image.Id);
    assert.equal(await label(rebuilt.built_image_id), value);
    assert.equal(await label(image.Id), 'default');
    assert.equal((await inspectImage(engine, tag)).Id, base.Id);
    assert.equal((await db.selectFrom('deployment_records').select('id').execute()).length, 0);
    await db
      .updateTable('project_environment_sets')
      .set({ archived_at: Date.now() })
      .where('id', '=', set)
      .execute();
    await assert.rejects(rebuilds.preview(project, { artifactId: rebuilt.id }, user), /变量来源/);
  } finally {
    for (const ref of [...refs].filter(Boolean).reverse())
      if (await inspectImage(engine, ref)) await removeImage(engine, ref);
  }
}
module.exports = { verifyLiveGraphRebuild };
