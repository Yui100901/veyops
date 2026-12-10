const assert = require('node:assert/strict');
const { randomUUID } = require('node:crypto');

module.exports = async function checkResources({ db, old, origin, request, admin }) {
  async function send(host, route, method, body, status) {
    const res = await request(host, route, admin, method, body);
    assert.equal(res.status, status, method + ' ' + route + ' ' + (await res.clone().text()));
    return (await res.json()).data;
  }
  const slug = 'wave2-editable';
  const project = await send(
    origin,
    '/projects',
    'POST',
    {
      slug,
      name: 'Resource parity',
      services: [
        { slug: 'api', name: 'API', addresses: [{ name: 'Home', url: 'https://portal.test/' }] },
      ],
      artifactDefinitions: [
        { kind: 'DIRECTORY', slug: 'bundle', name: 'Build', serviceSlugs: ['api'] },
      ],
      environmentSets: [{ name: 'Testing' }],
    },
    201,
  );
  const base = '/projects/' + project.id;
  const svc = project.services[0];
  const definitions = base + '/artifact-definitions';
  const initial = await send(old, definitions, 'GET', undefined, 200);
  assert.deepEqual(await send(origin, definitions, 'GET', undefined, 200), initial);
  const image = await send(
    origin,
    definitions,
    'POST',
    { name: 'Image', kind: 'DOCKER_IMAGE', slug: 'registry.test/demo', serviceIds: [svc.id] },
    201,
  );
  const updated = await send(
    origin,
    definitions + '/' + image.id,
    'PATCH',
    { name: 'Published image', serviceIds: [] },
    200,
  );
  assert.deepEqual(await send(old, definitions + '/' + image.id, 'GET', undefined, 200), updated);
  await send(
    origin,
    base + '/services/' + svc.id + '/artifact-definitions',
    'PUT',
    { artifactDefinitionIds: [initial[0].id, image.id] },
    200,
  );
  const repo = randomUUID();
  await db
    .insertInto('repositories')
    .values({
      id: repo,
      project_id: project.id,
      name: 'Archive fixture',
      clone_url: 'https://archive.test/r.git',
      default_branch: '',
      created_at: 1,
      updated_at: 1,
    })
    .execute();
  const links = '/services/' + svc.id + '/repositories';
  assert.deepEqual(
    await send(
      origin,
      links,
      'PUT',
      { repositories: [{ repositoryId: repo, repoPath: 'svc', isPrimary: true }] },
      200,
    ),
    await send(old, links, 'GET', undefined, 200),
  );
  const target = base + '/repositories/' + repo;
  const statuses = async (route, state) => {
    for (const host of [old, origin]) {
      const res = await request(host, route, admin, 'DELETE');
      assert.equal(res.status, 409);
      assert.ok((await res.json()).error.references.some((ref) => ref.state === state));
    }
  };
  await statuses(target, 'CONFIGURED');
  await send(old, links, 'PUT', { repositories: [] }, 200);
  const user = (await send(origin, '/auth/me', 'GET', undefined, 200)).id;
  const version = randomUUID();
  const flows = [
    {
      id: 'main',
      name: 'deploy',
      model: 'FLOW_V2',
      nodes: [
        {
          id: 'start',
          name: 'Entry',
          type: 'START',
          start: { sources: [{ id: 'src', repositoryId: repo }], release: { serviceId: svc.id } },
        },
      ],
    },
  ];
  await db
    .insertInto('execution_graph_versions')
    .values({
      id: version,
      graph_id: project.id,
      version: 1,
      source_revision: 1,
      created_at: 2,
      created_by: user,
      definition_json: JSON.stringify({ flows }),
    })
    .execute();
  await statuses(target, 'RUNNABLE');
  await db
    .updateTable('execution_graph_versions')
    .set({ retired_at: 3 })
    .where('id', '=', version)
    .execute();
  await send(origin, target, 'DELETE', undefined, 200);
  await send(origin, base + '/services/' + svc.id, 'DELETE', undefined, 200);
  assert.deepEqual(await send(old, base + '/services', 'GET', undefined, 200), []);
  await send(origin, base, 'DELETE', undefined, 200);
};
