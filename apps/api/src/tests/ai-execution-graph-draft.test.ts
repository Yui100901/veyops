import 'reflect-metadata';
import assert from 'node:assert/strict';
import test from 'node:test';
import { AiExecutionGraphDraftService } from '../modules/ai/ai-execution-graph-draft';
import { compileCanvas } from '../modules/execution-graphs/execution-graph-canvas';

const projectId = '0d1c0206-da3a-49e9-9d2f-43a2de5f824e';
const repositoryId = 'cb043719-f7a1-418a-9c4e-8f4c9adcdbf1';
const serviceId = 'c4c92a33-ea48-460e-a2d2-764a1ae58219';
const serverId = 'bf2bf2c4-a76d-4cbf-8087-5765bc44a9a5';
const environmentSetId = 'e255e9c0-2d9e-4f44-8e08-bdb1e2e57d8b';
const frontendImageId = '9bd50b98-9d53-422e-8065-d784db40e88a';
const backendImageId = '859060de-a90c-4130-9261-bc2be529a580';
const composeId = '2db3cb0b-9844-40d0-af60-fa6e92193a4c';
const commitSha = 'a'.repeat(40);
const repoSecret = 'example-fake-password-33';
const files = [
  { path: 'DEPLOY.md', kind: 'deployment', content: `build and deploy\npassword=${repoSecret}` },
  { path: 'frontend/Dockerfile', kind: 'configuration', content: 'FROM busybox:1.36' },
  { path: 'frontend/index.html', kind: 'source', content: '<main>Frontend</main>' },
  { path: 'backend/Dockerfile', kind: 'configuration', content: 'FROM busybox:1.36\nEXPOSE 8080' },
  {
    path: 'compose.yaml',
    kind: 'configuration',
    content:
      'services:\n  front:\n    image: ${VEYOPS_ARTIFACT_FRONTEND}\n  back:\n    image: ${VEYOPS_ARTIFACT_BACKEND}\n',
  },
];

function fixture(recipe: unknown) {
  const calls: unknown[][] = [];
  const argumentsForService = [
    {
      get: async () => ({
        repositories: [
          { id: repositoryId, name: 'demo', cloneUrl: 'https://example.test/demo.git' },
        ],
        services: [{ id: serviceId, name: 'demo', slug: 'demo' }],
      }),
    },
    {
      db: {
        selectFrom: () => {
          const query = {
            select: () => query,
            where: () => query,
            execute: async () => [{ name: 'fixture-host', osType: 'Debian' }],
            executeTakeFirst: async () => ({ id: environmentSetId, name: 'test-env' }),
          };
          return query;
        },
      },
    },
    {
      readAnalysisContext: async (...args: unknown[]) => {
        calls.push(['source', ...args]);
        return { files, lockfiles: [], commitSha };
      },
    },
    {
      snapshot: async () => ({}),
      assertRead: () => {},
      assertRepository: () => {},
    },
    { resolve: async () => ({ apiKey: 'fake-provider-private-key' }) },
    {
      complete: async (...args: unknown[]) => {
        calls.push(['provider', ...args]);
        return { content: JSON.stringify(recipe) };
      },
    },
    { record: async () => {} },
    {
      list: async () => [
        {
          id: frontendImageId,
          name: '前端镜像',
          slug: 'demo/frontend',
          kind: 'DOCKER_IMAGE',
          serviceIds: [],
        },
        {
          id: backendImageId,
          name: '后端镜像',
          slug: 'demo/backend',
          kind: 'DOCKER_IMAGE',
          serviceIds: [serviceId],
        },
        {
          id: composeId,
          name: 'Compose 文件',
          slug: 'compose',
          kind: 'FILE',
          serviceIds: [],
          relativePath: 'demo/compose.yaml',
        },
      ],
    },
  ] as unknown as ConstructorParameters<typeof AiExecutionGraphDraftService>;
  return { service: new AiExecutionGraphDraftService(...argumentsForService), calls };
}

test('AI graph proposal uses fixed repository evidence and compiles the reviewed parallel builds', async () => {
  const { service, calls } = fixture({
    name: '前后端部署',
    builds: [
      { directory: 'frontend', dockerfile: 'Dockerfile' },
      { directory: 'backend', dockerfile: 'Dockerfile' },
    ],
    artifacts: [
      { slug: 'demo/frontend', buildIndex: 1, key: 'FRONTEND' },
      { slug: 'demo/backend', buildIndex: 2, key: 'BACKEND' },
      { slug: 'compose', key: 'COMPOSE' },
    ],
    release: {
      command:
        'docker compose -f "$VEYOPS_ARTIFACT_COMPOSE" up -d && docker image ls "$VEYOPS_ARTIFACT_FRONTEND" "$VEYOPS_ARTIFACT_BACKEND"',
      healthCommand: 'docker compose -f "$VEYOPS_ARTIFACT_COMPOSE" ps',
    },
  });
  const ref = { kind: 'BRANCH' as const, value: 'release' };
  const proposal = await service.propose(projectId, { repositoryId, serviceId, ref }, 'operator');
  assert.deepEqual(calls[0], [
    'source',
    projectId,
    repositoryId,
    { branch: 'release', commitSha: undefined },
  ]);
  const payload = JSON.stringify(calls[1]?.[2]);
  assert.match(payload, /frontend\/index\.html/);
  assert.match(payload, /DEPLOY\.md/);
  assert.match(payload, /\[REDACTED\]/);
  assert.doesNotMatch(payload, new RegExp(repoSecret));
  const start = proposal.canvas.nodes.find(({ id }) => id === proposal.startId)!;
  assert.equal(start.start?.execution, undefined);
  assert.deepEqual(start.start?.sources?.[0].ref, ref);
  start.start!.execution = { serverId };
  const [flow] = compileCanvas(proposal.canvas, true).flows;
  assert.equal(flow?.model, 'FLOW_V2');
  assert.ok(flow?.nodes.some(({ type }) => type === 'PARALLEL'));
  assert.ok(flow?.nodes.some(({ type }) => type === 'JOIN'));
  assert.deepEqual(start.start?.release, { serviceId });
  assert.deepEqual(start.start?.artifacts, [
    { key: 'FRONTEND', artifactDefinitionId: frontendImageId },
    { key: 'BACKEND', artifactDefinitionId: backendImageId },
    { key: 'COMPOSE', artifactDefinitionId: composeId },
  ]);
  const builds = proposal.canvas.nodes.filter(({ operation }) => operation === 'BUILD');
  assert.deepEqual(proposal.canvas.nodes.find(({ type }) => type === 'END')?.finish?.artifacts, [
    { artifactDefinitionId: frontendImageId, buildNodeId: builds[0]?.id },
    { artifactDefinitionId: backendImageId, buildNodeId: builds[1]?.id },
    { artifactDefinitionId: composeId },
  ]);
  assert.ok(
    flow?.nodes.some(
      ({ type, shell }) => type === 'SHELL' && shell?.command?.startsWith('docker compose -f'),
    ),
  );
  assert.ok(
    flow?.nodes.some(({ type, shell }) => type === 'CHECK' && shell?.command?.endsWith(' ps')),
  );
  assert.equal(proposal.commitSha, commitSha);
});

test('AI keeps a compilable build draft when the proposed deployment references a missing artifact', async () => {
  const { service } = fixture({
    builds: [{ directory: 'backend', buildCommand: 'make build' }],
    artifacts: [{ slug: 'unconfigured', key: 'UNCONFIGURED' }],
    release: { command: 'cp "$VEYOPS_ARTIFACT_UNCONFIGURED" ./release' },
  });
  const { canvas, notes } = await service.propose(
    projectId,
    { repositoryId, serviceId },
    'operator',
  );
  const [flow] = compileCanvas(canvas, true).flows;
  assert.equal(
    flow?.nodes.some(({ type }) => type === 'SHELL'),
    false,
  );
  assert.deepEqual(flow?.nodes.find(({ type }) => type === 'START')?.start?.artifacts, []);
  assert.deepEqual(flow?.nodes.find(({ type }) => type === 'END')?.finish?.artifacts, []);
  assert.match(notes.join(' '), /尚未配置的产物/);
});

test('AI graph proposal rejects unknown repository selections and directories outside the evidence', async () => {
  const { service, calls } = fixture({ builds: [{ directory: 'invented', buildCommand: 'make' }] });
  await assert.rejects(
    service.propose(projectId, { repositoryId: serverId }, 'operator'),
    /当前项目/,
  );
  assert.equal(calls.length, 0);
  await assert.rejects(
    service.propose(projectId, { repositoryId }, 'operator'),
    /未生成可用的执行图/,
  );
});

test('AI draft attaches selected resource references and only proposes ports found in repository evidence', async () => {
  const { service, calls } = fixture({
    builds: [{ directory: 'backend', buildCommand: 'make build' }],
    service: {
      name: 'Backend',
      slug: 'demo',
      serviceType: 'API',
      ports: [
        { port: 8080, protocol: 'http', file: 'backend/Dockerfile' },
        { port: 8443, protocol: 'https', file: 'backend/Dockerfile' },
      ],
    },
  });
  const proposal = await service.propose(
    projectId,
    {
      repositoryId,
      suggestService: true,
      environmentSetId,
      serverIds: [serverId, serverId],
    },
    'operator',
  );
  assert.deepEqual(proposal.proposedService?.ports, [
    { port: 8080, protocol: 'http', file: 'backend/Dockerfile' },
  ]);
  assert.equal(proposal.proposedService?.slug, 'demo-2');
  const start = proposal.canvas.nodes.find(({ id }) => id === proposal.startId)?.start;
  assert.equal(start?.release?.serviceId, proposal.proposedService?.id);
  assert.deepEqual(start?.environmentEntries, [{ kind: 'SET', environmentSetId }]);
  assert.equal(start?.execution, undefined);
  const payload = JSON.stringify(calls[1]?.[2]);
  assert.match(payload, /fixture-host/);
  assert.match(payload, /test-env/);
});
