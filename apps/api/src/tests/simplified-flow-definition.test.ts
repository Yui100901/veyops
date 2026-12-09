import 'reflect-metadata';
import assert from 'node:assert/strict';
import test from 'node:test';
import { plainToInstance } from 'class-transformer';
import { validateSync } from 'class-validator';
import {
  canvasIssues,
  compileCanvas,
  withDraftCanvas,
} from '../modules/execution-graphs/execution-graph-canvas';
import { SaveGraphDraftDto } from '../modules/execution-graphs/execution-graph-definition';
import type { GraphCanvas } from '../modules/execution-graphs/execution-graph-definition';
import {
  legacySimplifiedSourceDirectory,
  simplifiedEffectiveFinish,
  simplifiedSourceDirectory,
  simplifiedWorkspaceInput,
  simplifiedWorkspaceRetention,
  validateSimplifiedSourceDirectories,
} from '../modules/execution-graphs/simplified-flow-definition';
import { GraphCompileError } from '../modules/execution-graphs/graph-fields';
import { graphResourceReferences } from '../modules/projects/project-resource-extraction';

const repositoryId = 'd408caad-b09a-4c8e-95a4-a74a44a60387';
const serviceId = 'ad122a9c-1026-43c2-a1f4-32b99ac5a40a';
const serverId = 'c225d607-01ed-46bf-9e43-4e1096ab165f';
const definitionId = '3e09e540-0d0b-41b8-96bc-98eb47fac029';
const secondDefinitionId = 'd6c1048c-082b-4f61-bd67-6b2356469272';

function deployment(): GraphCanvas {
  return {
    model: 'FLOW_V2',
    nodes: [
      {
        id: 'start',
        name: '开始',
        type: 'START',
        start: {
          sources: [{ id: 'source', repositoryId }],
          execution: { serverId },
          release: {
            serviceId,
          },
          artifacts: [],
        },
      },
      { id: 'checkout', name: '检出', type: 'FUNCTION', operation: 'CHECKOUT' },
      {
        id: 'build',
        name: '构建',
        type: 'FUNCTION',
        operation: 'BUILD',
        build: { repoPath: 'app', buildCommand: 'mkdir dist' },
      },
      {
        id: 'deploy',
        name: '部署',
        type: 'FUNCTION',
        operation: 'SHELL',
        shell: { command: 'test -d app/dist' },
      },
      {
        id: 'end',
        name: '结果',
        type: 'END',
        finish: { workspaceRetention: 'ALWAYS_KEEP', artifacts: [] },
      },
    ],
    edges: [
      { from: 'start', to: 'checkout' },
      { from: 'checkout', to: 'build' },
      { from: 'build', to: 'deploy' },
      { from: 'deploy', to: 'end' },
    ],
    endpoints: [{ startId: 'start', endId: 'end' }],
    templates: [],
  };
}

test('a V2 canvas publishes actions and resource references without generic bindings', () => {
  const accepted = plainToInstance(SaveGraphDraftDto, {
    expectedRevision: 1,
    definition: { canvas: deployment() },
  });
  assert.deepEqual(validateSync(accepted, { whitelist: true, forbidNonWhitelisted: true }), []);
  const graph = compileCanvas(accepted.definition.canvas!, true);
  const flow = graph.flows[0]!;
  assert.equal(flow.model, 'FLOW_V2');
  assert.equal(flow.compiled, undefined);
  assert.equal(flow.nodes[2]?.type, 'BUILD');
  assert.equal(flow.nodes[2]?.declaredPorts, undefined);
  assert.equal(flow.nodes[2]?.moduleId, undefined);
  const references = graphResourceReferences(graph, { state: 'RUNNABLE', sourceId: 'fixture' });
  assert.deepEqual(
    references.map(({ resourceType, resourceId, fieldId }) => [resourceType, resourceId, fieldId]),
    [
      ['REPOSITORY', repositoryId, 'start.sources.source.repositoryId'],
      ['SERVER', serverId, 'start.execution.serverId'],
      ['SERVICE', serviceId, 'start.release.serviceId'],
    ],
  );
});

test('workspace cleanup policy is independent from explicit artifact registration', () => {
  const canvas = deployment();
  const [start, , , , end] = canvas.nodes;
  start!.start!.artifacts = [{ key: 'OUTPUT', artifactDefinitionId: definitionId }];
  for (const policy of ['ALWAYS_CLEAN', 'KEEP_ON_FAILURE', 'ALWAYS_KEEP'] as const) {
    end!.finish = {
      workspaceRetention: policy,
      artifacts: [{ artifactDefinitionId: definitionId }],
    };
    const accepted = plainToInstance(SaveGraphDraftDto, {
      expectedRevision: 1,
      definition: { canvas },
    });
    assert.deepEqual(validateSync(accepted, { whitelist: true, forbidNonWhitelisted: true }), []);
    const graph = compileCanvas(accepted.definition.canvas!, true);
    const compiled = graph.flows[0]!.nodes.at(-1)!.finish!;
    assert.equal(simplifiedWorkspaceRetention(compiled), policy);
    assert.deepEqual(JSON.parse(JSON.stringify(compiled.artifacts)), [
      { artifactDefinitionId: definitionId },
    ]);
  }
  const invalid = plainToInstance(SaveGraphDraftDto, {
    expectedRevision: 1,
    definition: {
      canvas: {
        ...canvas,
        nodes: canvas.nodes.map((node) =>
          node.id === end!.id ? { ...node, finish: { workspaceRetention: 'FOREVER' } } : node,
        ),
      },
    },
  });
  assert.notEqual(validateSync(invalid, { whitelist: true, forbidNonWhitelisted: true }).length, 0);
  assert.equal(simplifiedWorkspaceRetention({}), 'KEEP_ON_FAILURE');
  assert.equal(simplifiedWorkspaceRetention({ saveWorkspace: true }), 'ALWAYS_KEEP');
  assert.equal(simplifiedWorkspaceRetention({ saveWorkspace: false }), 'ALWAYS_CLEAN');
});

test('historical Compose projections remain readable and cannot be published again', () => {
  const canvas = deployment();
  const [start, , , deploy, end] = canvas.nodes;
  delete start!.start!.sources;
  delete start!.start!.artifacts;
  start!.start!.release!.artifactSource = 'RUN_PARAMETER';
  delete deploy!.shell;
  deploy!.operation = 'DEPLOY_ARTIFACT';
  deploy!.deploy = { method: 'COMPOSE' };
  delete end!.finish!.artifacts;
  end!.finish!.images = [{ id: 'image', name: 'fixture/image', source: 'BUILT_IN' }];
  canvas.nodes = [start!, deploy!, end!];
  canvas.edges = [
    { from: start!.id, to: deploy!.id },
    { from: deploy!.id, to: end!.id },
  ];

  end!.finish!.workspaceRetention = 'ALWAYS_KEEP';
  const { flows } = compileCanvas(canvas, false);
  const effective = simplifiedEffectiveFinish(flows[0]!.nodes, end!.finish!, true);
  assert.equal(effective.workspaceRetention, 'ALWAYS_KEEP');
  assert.equal(effective.images, undefined);
  assert.equal(canvasIssues(canvas)[0]?.fieldId, 'start.release.artifactSource');
  delete start!.start!.release!.artifactSource;
  assert.equal(canvasIssues(canvas)[0]?.fieldId, 'finish.images');
  delete end!.finish!.images;
  assert.equal(canvasIssues(canvas)[0]?.nodeId, deploy!.id);
});

test('parallel Docker builds register two named images for a delivery command', () => {
  const canvas = deployment();
  const [start, checkout, front, deploy, finish] = canvas.nodes;
  front!.build = { repoPath: 'app/front', dockerfilePath: 'Dockerfile' };
  const back = {
    id: 'build-back',
    name: '构建后端',
    type: 'FUNCTION' as const,
    operation: 'BUILD' as const,
    build: { repoPath: 'app/back', dockerfilePath: 'Dockerfile' },
  };
  canvas.nodes.push(back);
  canvas.edges.push({ from: checkout!.id, to: back.id }, { from: back.id, to: deploy!.id });
  start!.start!.artifacts = [
    { key: 'FRONT', artifactDefinitionId: definitionId },
    { key: 'BACK', artifactDefinitionId: secondDefinitionId },
  ];
  deploy!.shell = {
    command: 'docker image inspect "$VEYOPS_ARTIFACT_FRONT" "$VEYOPS_ARTIFACT_BACK"',
  };
  finish!.finish!.artifacts = [
    { artifactDefinitionId: definitionId, buildNodeId: front!.id },
    { artifactDefinitionId: secondDefinitionId, buildNodeId: back.id },
  ];
  assert.doesNotThrow(() => compileCanvas(canvas, true));

  finish!.finish!.artifacts[1]!.buildNodeId = 'unrelated';
  assert.equal(canvasIssues(canvas)[0]?.fieldId, 'finish.artifacts.1.buildNodeId');

  finish!.finish!.artifacts[1]!.buildNodeId = back.id;
  start!.start!.artifacts[1]!.key = 'FRONT';
  assert.equal(canvasIssues(canvas)[0]?.fieldId, 'start.artifacts.1.key');
});

function existingCanvas(): GraphCanvas {
  return {
    nodes: [
      {
        id: 'old-start',
        name: '原开始',
        type: 'START',
        inputs: [{ id: 'name', name: '原参数', type: 'TEXT' }],
      },
      { id: 'old-log', name: '原日志', type: 'LOG', message: 'existing' },
      { id: 'old-end', name: '原结束', type: 'END' },
    ],
    edges: [
      { from: 'old-start', to: 'old-log' },
      { from: 'old-log', to: 'old-end' },
    ],
    endpoints: [{ startId: 'old-start', endId: 'old-end', serviceId }],
    templates: [
      {
        id: 'old-library',
        name: '原节点模板',
        type: 'FUNCTION',
        operation: 'CHECKOUT',
        inputDefaults: { repository: repositoryId },
      },
    ],
  };
}

function combinedCanvas(legacy = existingCanvas()): GraphCanvas {
  const added = deployment();
  return {
    nodes: [
      ...legacy.nodes,
      ...added.nodes.map((node) => ({ ...node, model: 'FLOW_V2' as const })),
    ],
    edges: [...legacy.edges, ...added.edges],
    endpoints: [...legacy.endpoints, ...added.endpoints],
    templates: [...legacy.templates, ...added.templates],
  };
}

test('an appended V2 chain preserves the legacy projection, resources, and draft nodes', () => {
  const legacy = existingCanvas();
  const old = compileCanvas(legacy, true);
  const mixed = combinedCanvas(legacy);
  const accepted = plainToInstance(SaveGraphDraftDto, {
    expectedRevision: 1,
    definition: { canvas: mixed },
  });
  assert.deepEqual(validateSync(accepted, { whitelist: true, forbidNonWhitelisted: true }), []);
  const published = compileCanvas(accepted.definition.canvas!, true);
  assert.deepEqual(JSON.parse(JSON.stringify(published.flows[0])), old.flows[0]);
  assert.equal(published.flows[1]?.model, 'FLOW_V2');
  assert.equal(published.flows[1]?.nodes[1]?.declaredPorts, undefined);
  assert.equal(published.canvas?.templates[0]?.inputDefaults?.repository, repositoryId);

  const references = graphResourceReferences(published, { state: 'RUNNABLE', sourceId: 'mixed' });
  assert.ok(
    references.some(
      (reference) =>
        reference.flowId === 'old-start' &&
        reference.resourceType === 'SERVICE' &&
        reference.resourceId === serviceId,
    ),
  );
  assert.ok(
    references.some(
      (reference) =>
        reference.flowId === 'start' &&
        reference.resourceType === 'REPOSITORY' &&
        reference.resourceId === repositoryId,
    ),
  );

  mixed.endpoints.pop();
  const draft = compileCanvas(mixed, false);
  const draftReferences = graphResourceReferences(draft, { state: 'DRAFT', sourceId: 'mixed' });
  assert.ok(
    draftReferences.some(
      (reference) =>
        reference.nodeId === 'start' &&
        reference.resourceType === 'REPOSITORY' &&
        reference.resourceId === repositoryId,
    ),
  );
});

test('mixed canvases reject cross-model links and legacy fields on new V2 nodes', () => {
  const mixed = combinedCanvas();
  const edge = { from: 'old-log', to: 'checkout' };
  mixed.edges.push(edge);
  assert.deepEqual(canvasIssues(mixed)[0]?.edge, edge);
  mixed.edges.pop();

  mixed.endpoints[0]!.endId = 'end';
  assert.equal(canvasIssues(mixed)[0]?.nodeId, 'old-start');
  mixed.endpoints[0]!.endId = 'old-end';

  mixed.nodes.find(({ id }) => id === 'checkout')!.inputs = [];
  assert.equal(canvasIssues(mixed)[0]?.fieldId, 'inputs');
  delete mixed.nodes.find(({ id }) => id === 'checkout')!.inputs;

  mixed.nodes[1] = { id: 'old-log', name: '调用', type: 'FLOW_CALL', flowId: 'start' };
  assert.match(canvasIssues(mixed)[0]!.message, /相同编排类型/);
});

test('older flow-only drafts preserve endpoint settings and remap references when converted', () => {
  const legacy = existingCanvas();
  const flow = {
    id: 'old-log',
    name: '原流程',
    nodes: legacy.nodes,
    edges: legacy.edges,
    serviceId,
    inputBindings: {
      'old-log': { source: { kind: 'OUTPUT' as const, nodeId: 'old-start', fieldId: 'name' } },
    },
    environmentBindings: { 'old-end': { SETTING: { kind: 'INPUT' as const, fieldId: 'name' } } },
    outputBindings: {
      result: {
        kind: 'FIRST_AVAILABLE' as const,
        sources: [{ kind: 'OUTPUT' as const, nodeId: 'old-log', fieldId: 'result' }],
      },
    },
    edgeSelections: { 'old-start': ['old-log'], 'old-log': ['old-end'] },
  };
  const { canvas } = withDraftCanvas({ flows: [flow] });
  const newActionId = canvas.nodes[1]!.id;
  assert.notEqual(newActionId, 'old-log');
  assert.deepEqual(canvas.endpoints[0], {
    startId: flow.id,
    endId: 'old-end',
    serviceId,
    inputBindings: {
      [newActionId]: { source: { kind: 'OUTPUT', nodeId: flow.id, fieldId: 'name' } },
    },
    environmentBindings: flow.environmentBindings,
    outputBindings: {
      result: {
        kind: 'FIRST_AVAILABLE',
        sources: [{ kind: 'OUTPUT', nodeId: newActionId, fieldId: 'result' }],
      },
    },
    edgeSelections: { [flow.id]: [newActionId], [newActionId]: ['old-end'] },
  });
});

test('V2 rejects legacy writes and still permits saving incomplete configurations', () => {
  const canvas = deployment();
  canvas.nodes[2]!.inputs = [];
  assert.equal(canvasIssues(canvas)[0]?.fieldId, 'inputs');
  assert.throws(() => compileCanvas(canvas, false), /旧字段/);
  delete canvas.nodes[2]!.inputs;
  canvas.endpoints[0]!.outputBindings = {};
  assert.equal(canvasIssues(canvas)[0]?.fieldId, 'outputBindings');
  delete canvas.endpoints[0]!.outputBindings;
  delete canvas.nodes[0]!.start!.release!.serviceId;
  assert.doesNotThrow(() => compileCanvas(canvas, false));
  assert.equal(canvasIssues(canvas)[0]?.fieldId, 'start.release.serviceId');
});

test('V2 computes safe repository roots and diagnoses every colliding source row', () => {
  const url = 'https://git.example.com/team/example.git';
  assert.equal(simplifiedSourceDirectory(url), 'example');
  assert.equal(legacySimplifiedSourceDirectory(url, './parent/'), 'parent/example');
  assert.throws(() => legacySimplifiedSourceDirectory(url, '../outside'), /路径/);
  assert.throws(() => legacySimplifiedSourceDirectory(url, '.git/submodules'), /保留名称/);
  assert.throws(() => simplifiedSourceDirectory('https://git.example.com/foo%2fbar.git'), /安全/);
  const canvas = deployment();
  canvas.nodes[0]!.start!.sources!.push({
    id: 'second',
    repositoryId,
  });
  const flow = compileCanvas(canvas, true).flows[0]!;
  assert.throws(
    () => validateSimplifiedSourceDirectories(flow, new Map([[repositoryId, url]])),
    (error) =>
      error instanceof GraphCompileError &&
      error.issues.map(({ fieldId }) => fieldId).join(',') ===
        'start.sources.source.repositoryId,start.sources.second.repositoryId',
  );
});

test('V2 rejects superseded start fields and permits an explicit historical directory input', () => {
  const old = deployment();
  Object.assign(old.nodes[0]!.start!.sources![0]!, {
    parentDirectory: 'nested',
    allowRefOverride: true,
  });
  Object.assign(old.nodes[0]!.start!.release!, { reuseExecutionServer: true, contentPath: 'dist' });
  const input = plainToInstance(SaveGraphDraftDto, {
    expectedRevision: 1,
    definition: { canvas: old },
  });
  const problems = JSON.stringify(
    validateSync(input, { whitelist: true, forbidNonWhitelisted: true }),
  );
  for (const key of ['parentDirectory', 'allowRefOverride', 'reuseExecutionServer', 'contentPath'])
    assert.match(problems, new RegExp('property ' + key + ' should not exist'));

  const canvas = deployment();
  delete canvas.nodes[0]!.start!.sources;
  assert.equal(canvasIssues(canvas)[0]?.fieldId, 'start.sources');
  delete canvas.nodes[0]!.start!.release;
  canvas.nodes[0]!.start!.artifacts = [
    { key: 'WORKSPACE', artifactDefinitionId: definitionId, source: 'RUN_PARAMETER' },
  ];
  canvas.nodes = canvas.nodes.filter(({ id }) => id !== 'checkout');
  canvas.nodes.find(({ id }) => id === 'build')!.build = {
    buildCommand: 'test -d "$VEYOPS_ARTIFACT_WORKSPACE" && mkdir -p app/dist',
  };
  canvas.edges = canvas.edges.filter(({ from, to }) => from !== 'checkout' && to !== 'checkout');
  canvas.edges.unshift({ from: 'start', to: 'build' });
  const [flow] = compileCanvas(canvas, true).flows;
  assert.equal(simplifiedWorkspaceInput(flow!), undefined);
  assert.equal(flow!.nodes[0]!.start!.artifacts![0]!.key, 'WORKSPACE');
});

test('V2 command flows can have independent steps in parallel paths', () => {
  const canvas = deployment();
  canvas.nodes.push({
    id: 'write',
    name: '写入文件',
    type: 'FUNCTION',
    operation: 'SHELL',
    shell: { command: 'touch ready' },
  });
  canvas.edges.push({ from: 'checkout', to: 'write' }, { from: 'write', to: 'end' });
  assert.deepEqual(canvasIssues(canvas), []);
  canvas.edges.at(-1)!.to = 'deploy';
  assert.deepEqual(canvasIssues(canvas), []);
});

test('user-authored Docker commands survive graph compilation verbatim', () => {
  const canvas = deployment();
  const source = 'docker compose -f "$PWD/compose.yaml" config\ndocker image ls --no-trunc';
  canvas.nodes[3]!.shell!.command = source;
  assert.equal(
    compileCanvas(canvas, true).flows[0]!.nodes.find((n) => n.id === 'deploy')?.shell?.command,
    source,
  );
});
