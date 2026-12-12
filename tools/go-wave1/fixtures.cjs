module.exports = async function seedProjection(db, project, serviceId, id) {
  const host = '10000000-0000-4000-8000-000000000001';
  const owner = await db
    .selectFrom('projects')
    .select('created_by')
    .where('id', '=', project)
    .executeTakeFirstOrThrow();
  const graph = await db
    .selectFrom('execution_graphs')
    .select('id')
    .where('project_id', '=', project)
    .executeTakeFirstOrThrow();
  const timestamp = 1700000000000;
  await db
    .insertInto('projects')
    .values(
      Array.from({ length: 55 }, (_, i) => ({
        id: id(i + 100),
        name: 'zz bulk ' + String(i).padStart(2, '0'),
        slug: 'bulk-' + i,
        created_by: owner.created_by,
        created_at: timestamp,
        updated_at: timestamp,
      })),
    )
    .execute();
  await db
    .insertInto('execution_flow_runs')
    .values({
      id: id(20),
      project_id: project,
      graph_id: graph.id,
      version: 1,
      flow_id: id(21),
      flow_name: '历史部署',
      created_by: owner.created_by,
      idempotency_key: id(22),
      request_hash: 'fixture',
      configuration_hash: 'fixture',
      inputs_json: JSON.stringify({ simplified: { serviceId } }),
      execution_server_id: host,
      status: 'FAILED',
      created_at: timestamp,
      finished_at: timestamp + 20,
    })
    .execute();
  await db
    .insertInto('execution_node_runs')
    .values({
      id: id(23),
      run_id: id(20),
      node_id: id(24),
      name: '部署',
      node_type: 'SHELL',
      position: 0,
      status: 'FAILED',
      log: '',
    })
    .execute();
  await db
    .insertInto('server_image_inventories')
    .values({
      server_id: host,
      endpoint: JSON.stringify([host, '127.0.0.1', 22, 'fixture', '']),
      observed_at: timestamp,
      images_json: JSON.stringify([
        { imageId: 'sha256:' + '3'.repeat(64), tags: ['registry.example/app:latest'], digests: [] },
      ]),
    })
    .execute();
};
