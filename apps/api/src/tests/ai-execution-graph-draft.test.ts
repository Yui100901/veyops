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
const unrelatedRepositoryId = 'be9f90c3-e388-41dc-8f83-3fa835192c7a';
const commitSha = 'a'.repeat(40);
const repoSecret = 'example-fake-password-33';
const variableSecret = 'fixture-variable-value-never-sent';
const projectRepository = {
  id: repositoryId,
  name: 'demo',
  cloneUrl: 'https://example.test/demo.git',
};
const secondaryRepository = {
  id: '9286587b-ad89-40e0-b79d-fde41a31b34d',
  name: '后端仓库',
  cloneUrl: 'git@example.test:fixtures/backend-api.git',
};
const thirdRepository = {
  id: '30cb2067-e2fc-4574-8f52-a592aaf7ce6a',
  name: 'demo-extra',
  cloneUrl: 'https://example.test/demo-extra.git',
};
const fourthRepository = {
  id: '28c88145-5078-4861-b4c2-f9b987c843af',
  name: 'docs',
  cloneUrl: 'https://example.test/docs.git',
};
const backSha = 'b'.repeat(40);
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

function fixture(
  recipe: unknown,
  options: {
    noRepository?: boolean;
    extraRepositories?: Array<typeof projectRepository>;
    failRepositories?: string[];
    denySource?: boolean;
  } = {},
) {
  const calls: unknown[][] = [];
  const argumentsForService = [
    {
      get: async () => ({
        name: 'Fixture project',
        slug: 'fixture-project',
        description: 'Integration tests',
        tags: ['test'],
        repositories: options.noRepository
          ? []
          : [
              projectRepository,
              {
                id: unrelatedRepositoryId,
                name: 'denied-repository',
                cloneUrl: 'https://denied.example.test/private',
              },
              ...(options.extraRepositories ?? []),
            ],
        services: [{ id: serviceId, name: 'demo', slug: 'demo', serviceType: 'WEB' }],
        environments: [{ name: '测试环境', slug: 'test', environmentType: 'TESTING' }],
      }),
    },
    {
      db: {
        selectFrom: (table: string) => {
          const rows: Record<string, unknown[]> = {
            servers: [{ id: serverId, name: 'fixture-host', osType: 'Debian' }],
            project_environment_sets: [{ id: environmentSetId, name: 'test-env' }],
            project_environment_set_variables: [
              {
                environment_set_id: environmentSetId,
                key: 'DEPLOY_SECRET',
                value_text: variableSecret,
              },
            ],
            project_variables: [{ key: 'SERVICE_MODE', value_text: variableSecret }],
            execution_graphs: [
              {
                id: projectId,
                draft_json: JSON.stringify({
                  flows: [{ id: 'test-flow', name: '当前执行流', nodes: [] }],
                }),
              },
            ],
          };
          const query = {
            select: () => query,
            where: () => query,
            orderBy: () => query,
            execute: async () => rows[table] ?? [],
            executeTakeFirst: async () => rows[table]?.[0],
          };
          return query;
        },
      },
    },
    {
      readAnalysisContext: async (...args: unknown[]) => {
        calls.push(['source', ...args]);
        if (options.failRepositories?.includes(String(args[1])))
          throw new Error(`raw upstream error: ${repoSecret}`);
        const ref = args[2] as { branch?: string; commitSha?: string };
        if (args[1] === secondaryRepository.id)
          return {
            branch: ref.branch ?? 'develop',
            commitSha: ref.commitSha ?? backSha,
            files: [
              { path: 'README.md', kind: 'description', content: 'Python service' },
              { path: 'pyproject.toml', kind: 'configuration', content: 'name = "back"' },
            ],
            lockfiles: ['uv.lock'],
          };
        return { files, lockfiles: [], branch: ref.branch ?? 'main', commitSha };
      },
    },
    {
      snapshot: async () => ({}),
      assertRead: () => {},
      assertRepository: () => {},
      allowedRepository: (id: string) => id !== unrelatedRepositoryId,
      allowedServer: () => true,
      scopes: () =>
        options.denySource ? [{ deniedActions: ['analyze_repository_deployment'] }] : [],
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
      { slug: 'demo/frontend', buildIndex: 1 },
      { slug: 'demo/backend', buildIndex: 2 },
      { slug: 'compose' },
    ],
    release: {
      command:
        'docker compose -f "$VEYOPS_ARTIFACT_COMPOSE" up -d && docker image ls "$VEYOPS_ARTIFACT_DEMO_FRONTEND" "$VEYOPS_ARTIFACT_DEMO_BACKEND"',
      healthCommand: 'docker compose -f "$VEYOPS_ARTIFACT_COMPOSE" ps',
    },
  });
  const ref = { kind: 'BRANCH' as const, value: 'release' };
  const proposal = await service.propose(projectId, { repositoryId, serviceId, ref }, 'operator');
  assert.ok(proposal.kind === 'DRAFT');
  assert.deepEqual(calls[0], [
    'source',
    projectId,
    repositoryId,
    { branch: 'release', commitSha: undefined },
  ]);
  const payload = JSON.stringify(calls[1]?.[2]);
  assert.match(payload, /frontend\/index\.html/);
  assert.match(payload, /DEPLOY\.md/);
  assert.match(payload, /VEYOPS_ARTIFACT_DEMO_FRONTEND/);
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
    { artifactDefinitionId: frontendImageId },
    { artifactDefinitionId: backendImageId },
    { artifactDefinitionId: composeId },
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
    artifacts: [{ slug: 'unconfigured' }],
    release: { command: 'cp "$VEYOPS_ARTIFACT_UNCONFIGURED" ./release' },
  });
  const proposal = await service.propose(projectId, { repositoryId, serviceId }, 'operator');
  assert.ok(proposal.kind === 'DRAFT');
  const { canvas, notes } = proposal;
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
  assert.ok(proposal.kind === 'DRAFT');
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

test('project advice includes scoped resource summaries and never sends stored variable values', async () => {
  const { service, calls } = fixture({ answer: '目前已有当前执行流和 Compose 文件。' });
  const proposal = await service.propose(
    projectId,
    { mode: 'ADVICE', instructions: '项目现在有什么资源？' },
    'operator',
  );
  assert.ok(proposal.kind === 'ADVICE');
  assert.match(proposal.answer, /当前执行流/);
  assert.equal(proposal.commitSha, undefined);
  assert.equal(calls.length, 1);
  assert.equal(calls[0]?.[0], 'provider');
  const payload = JSON.stringify(calls[0]?.[2]);
  for (const key of [
    'fixture-project',
    'test-env',
    'SERVICE_MODE',
    'DEPLOY_SECRET',
    'Compose 文件',
    '当前执行流',
  ])
    assert.ok(payload.includes(key));
  for (const key of [variableSecret, 'denied-repository', projectRepository.cloneUrl])
    assert.ok(!payload.includes(key));
});

test('a direct project question reads both named repositories and sends distinct fixed evidence', async () => {
  const { service, calls } = fixture(
    { answer: 'demo 是前端，backend-api 是 Python 服务，参考各自的项目文件。' },
    { extraRepositories: [secondaryRepository, thirdRepository] },
  );
  const proposal = await service.propose(
    projectId,
    { mode: 'ADVICE', instructions: '仓库 demo 和 backend-api 分别是什么项目？' },
    'operator',
  );
  assert.ok(proposal.kind === 'ADVICE');
  assert.deepEqual(
    calls.filter(([source]) => source === 'source').map(([, , id]) => id),
    [repositoryId, secondaryRepository.id],
  );
  assert.deepEqual(
    proposal.repositoryEvidence?.map(({ name, branch, commitSha, status }) => ({
      name,
      branch,
      commitSha,
      status,
    })),
    [
      { name: 'demo', branch: 'main', commitSha, status: 'READ' },
      { name: '后端仓库', branch: 'develop', commitSha: backSha, status: 'READ' },
    ],
  );
  assert.ok(proposal.files.includes('demo/DEPLOY.md'));
  assert.ok(proposal.files.includes('后端仓库/pyproject.toml'));
  const payload = JSON.stringify(calls.find(([source]) => source === 'provider')?.[2]);
  assert.match(payload, /Python service/);
  assert.match(payload, /uv\.lock/);
  assert.match(payload, /frontend\/index\.html/);
  assert.doesNotMatch(payload, new RegExp(repoSecret));
});

test('explicit focus keeps its Git ref while other named repositories can fail independently', async () => {
  const { service, calls } = fixture(
    { answer: '已核对后端仓库；demo 暂时无法读取。' },
    { extraRepositories: [secondaryRepository], failRepositories: [repositoryId] },
  );
  const proposal = await service.propose(
    projectId,
    {
      mode: 'ADVICE',
      repositoryId: secondaryRepository.id,
      ref: { kind: 'BRANCH', value: 'dev-preview' },
      instructions: '请对比 demo 和后端仓库的入口',
    },
    'operator',
  );
  assert.ok(proposal.kind === 'ADVICE');
  assert.equal(proposal.repositoryEvidence?.[0]?.branch, 'dev-preview');
  assert.equal(proposal.repositoryEvidence?.[1]?.status, 'UNAVAILABLE');
  assert.deepEqual(proposal.notes, ['未能读取「demo」的源码证据。']);
  assert.doesNotMatch(
    JSON.stringify(calls.find(([source]) => source === 'provider')?.[2]),
    /raw upstream error/,
  );
});

test('generic repository questions have a bounded source scope and honor disabled source access', async () => {
  const extraRepositories = [secondaryRepository, thirdRepository, fourthRepository];
  const { service, calls } = fixture(
    { answer: '可读取的项目使用了多个技术栈。' },
    { extraRepositories },
  );
  const input = { mode: 'ADVICE', instructions: '项目各个仓库使用什么技术栈？' } as const;
  const proposal = await service.propose(projectId, input, 'operator');
  assert.ok(proposal.kind === 'ADVICE');
  const sources = calls.filter(([kind]) => kind === 'source').map(([, , id]) => id);
  assert.deepEqual(sources, [repositoryId, secondaryRepository.id, thirdRepository.id]);
  assert.match(proposal.notes[0] ?? '', /本次未读取 1 个仓库/);

  const denied = fixture(
    { answer: '本次可用信息只包含仓库列表。' },
    { extraRepositories, denySource: true },
  );
  await denied.service.propose(projectId, input, 'operator');
  assert.deepEqual(
    denied.calls.map(([kind]) => kind),
    ['provider'],
  );
});

test('project draft falls back to a reviewed command flow without repository evidence', async () => {
  const { service, calls } = fixture(
    { steps: [{ name: '确认标识', command: 'printf "%s\\n" "$VEYOPS_PROJECT_SLUG"' }] },
    { noRepository: true },
  );
  const proposal = await service.propose(
    projectId,
    { instructions: '输出当前项目标识' },
    'operator',
  );
  assert.ok(proposal.kind === 'DRAFT');
  assert.equal(proposal.repositoryId, undefined);
  assert.equal(calls[0]?.[0], 'provider');
  const [flow] = compileCanvas(proposal.canvas, true).flows;
  assert.deepEqual(
    flow?.nodes.map(({ type }) => type),
    ['START', 'SHELL', 'END'],
  );
});

test('project draft wires referenced missing artifact definitions with temporary IDs', async () => {
  const { service, calls } = fixture({
    builds: [{ directory: 'frontend', buildCommand: 'npm run build' }],
    artifactDefinitions: [
      { name: '生成目录', slug: 'web-dist', kind: 'DIRECTORY', relativePath: 'demo/frontend/dist' },
      { name: '未使用', slug: 'unused', kind: 'DIRECTORY', relativePath: 'demo/unused' },
      { name: '无效', slug: 'secret-file', kind: 'FILE', relativePath: 'demo/.env' },
    ],
    artifacts: [{ slug: 'web-dist' }, { slug: 'secret-file' }],
    check: { directory: 'frontend', command: 'test -d "$VEYOPS_ARTIFACT_WEB_DIST"' },
  });
  const proposal = await service.propose(
    projectId,
    { instructions: '生成并检查前端构建目录' },
    'operator',
  );
  assert.ok(proposal.kind === 'DRAFT');
  assert.equal(calls[0]?.[2], repositoryId, 'auto-selects the sole authorized repository');
  assert.deepEqual(
    proposal.proposedArtifacts.map(({ slug }) => slug),
    ['web-dist'],
  );
  const [{ id }] = proposal.proposedArtifacts;
  assert.deepEqual(proposal.canvas.nodes[0]?.start?.artifacts, [{ artifactDefinitionId: id }]);
  assert.deepEqual(proposal.canvas.nodes.at(-1)?.finish?.artifacts, [{ artifactDefinitionId: id }]);
  assert.ok(proposal.canvas.nodes.some(({ operation }) => operation === 'CHECK'));
});
