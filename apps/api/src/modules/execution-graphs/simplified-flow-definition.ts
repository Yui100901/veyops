import { BadRequestException } from '@nestjs/common';
import { Type } from 'class-transformer';
import {
  ArrayMaxSize,
  ArrayUnique,
  IsArray,
  IsBoolean,
  IsIn,
  IsObject,
  IsString,
  IsUUID,
  Length,
  Matches,
  MaxLength,
  ValidateIf,
  ValidateNested,
} from 'class-validator';
import { posix } from 'node:path';
import { normalizeRelativePath } from '../pipelines/pipeline.validation';
import { isGitBranchName } from '../projects/git-ref';
import { httpCloneUrl } from '../projects/http-clone-url';
import { redactTaskLog } from '../tasks/task-log.service';
import type { GraphCanvas, GraphFlow, GraphNode } from './execution-graph-definition';
import { environmentFilePath } from './graph-environment';
import {
  GraphCompileError,
  safeGraphEnvironmentKey,
  type GraphDiagnostic,
  type GraphField,
} from './graph-fields';

const idFormat = /^[A-Za-z0-9_-]{1,64}$/;
const variableFormat = /^[a-zA-Z_][a-zA-Z0-9_]{0,127}$/;
const artifactKeyFormat = /^[A-Z][A-Z0-9_]{0,63}$/;
const shaFormat = /^(?:[a-f0-9]{40}|[a-f0-9]{64})$/i;

export class SimplifiedGitRef {
  @IsIn(['BRANCH', 'TAG', 'COMMIT']) kind!: 'BRANCH' | 'TAG' | 'COMMIT';
  @IsString() @Length(1, 255) value!: string;
}

export class SimplifiedSource {
  @Matches(idFormat) id!: string;
  @ValidateIf((_o, v) => v !== undefined) @IsUUID() repositoryId?: string;
  @ValidateIf((_o, v) => v !== undefined)
  @IsObject()
  @ValidateNested()
  @Type(() => SimplifiedGitRef)
  ref?: SimplifiedGitRef;
}

export class SimplifiedExecution {
  @ValidateIf((_o, v) => v !== undefined) @IsUUID() serverId?: string;
  @ValidateIf((_o, v) => v !== undefined)
  @IsArray()
  @ArrayMaxSize(100)
  @ArrayUnique()
  @IsUUID(undefined, { each: true })
  serverIds?: string[];
}

export function fixedFlowServerIds(execution?: SimplifiedExecution) {
  return execution?.serverIds ?? (execution?.serverId ? [execution.serverId] : []);
}

export type HistoricalSimplifiedExecution = SimplifiedExecution & {
  location?: 'INHERIT' | 'MANAGER' | 'TARGET';
  groupId?: string;
};

export type HistoricalSimplifiedRelease = SimplifiedRelease & {
  targets?: { serverIds?: string[]; groupIds?: string[] };
  contentPath?: string;
  reuseExecutionServer?: boolean;
};

export class SimplifiedComposeFile {
  @ValidateIf((_o, v) => v !== undefined) @Matches(idFormat) sourceId?: string;
  @IsString() @Length(1, 1024) path!: string;
}

export class SimplifiedRelease {
  @ValidateIf((_o, v) => v !== undefined) @IsUUID() serviceId?: string;
  @ValidateIf((_o, v) => v !== undefined) @IsUUID() artifactId?: string;
  @ValidateIf((_o, v) => v !== undefined) @IsUUID() artifactDefinitionId?: string;
  @ValidateIf((_o, v) => v !== undefined) @IsUUID() pathArtifactDefinitionId?: string;
  @ValidateIf((_o, v) => v !== undefined) @IsUUID() composeArtifactDefinitionId?: string;
  @ValidateIf((_o, v) => v !== undefined) @IsIn(['RUN_PARAMETER']) artifactSource?: 'RUN_PARAMETER';
  @ValidateIf((_o, v) => v !== undefined) @IsBoolean() useUpstreamArtifact?: boolean;
  @ValidateIf((_o, v) => v !== undefined) @IsBoolean() allowArtifactOverride?: boolean;
  @ValidateIf((_o, v) => v !== undefined) @Matches(idFormat) imageId?: string;
  @ValidateIf((_o, v) => v !== undefined)
  @IsArray()
  @ArrayMaxSize(20)
  @ArrayUnique()
  @Matches(idFormat, { each: true })
  imageIds?: string[];
  @ValidateIf((_o, v) => v !== undefined) @IsString() @MaxLength(255) upstreamArtifactName?: string;
  @ValidateIf((_o, v) => v !== undefined)
  @IsObject()
  @ValidateNested()
  @Type(() => SimplifiedComposeFile)
  compose?: SimplifiedComposeFile;
}

export function simplifiedUsesExistingArtifact(release?: SimplifiedRelease) {
  return Boolean(release?.artifactId || release?.useUpstreamArtifact || release?.artifactSource);
}

const artifactSources = ['CURRENT', 'FIXED', 'UPSTREAM', 'RUN_PARAMETER'] as const;
export type SimplifiedArtifactSource = (typeof artifactSources)[number];

export class SimplifiedArtifactInput {
  @ValidateIf((_o, v) => v !== undefined) @Matches(artifactKeyFormat) key?: string;
  @IsUUID() artifactDefinitionId!: string;
  @ValidateIf((_o, v) => v !== undefined)
  @IsIn(artifactSources)
  source?: SimplifiedArtifactSource;
  @ValidateIf((_o, v) => v !== undefined) @IsUUID() artifactId?: string;
}

export function simplifiedArtifactParameterKey(
  input: Pick<SimplifiedArtifactInput, 'key' | 'artifactDefinitionId'>,
) {
  return 'artifact:' + (input.key ?? input.artifactDefinitionId);
}

class SimplifiedVariableValue {
  @ValidateIf((_o, v) => v !== undefined) @IsString() @MaxLength(65536) value?: string;
  @ValidateIf((_o, v) => v !== undefined) @IsUUID() credentialId?: string;
}

export class SimplifiedVariable extends SimplifiedVariableValue {
  @Matches(variableFormat) key!: string;
  @ValidateIf((_o, v) => v !== undefined) @IsBoolean() allowOverride?: boolean;
}

export class SimplifiedDotenv {
  @Matches(idFormat) sourceId!: string;
  @IsString() @Length(1, 1024) path!: string;
}

class SimplifiedEnvironmentEntryType {
  @IsIn(['SET', 'FILE', 'VARIABLE']) kind!: 'SET' | 'FILE' | 'VARIABLE';
}

class SimplifiedEnvironmentSetEntry {
  @IsIn(['SET']) kind!: 'SET';
  @ValidateIf((_o, value) => value !== '') @IsUUID() environmentSetId!: string;
}

class SimplifiedEnvironmentFileEntry {
  @IsIn(['FILE']) kind!: 'FILE';
  @ValidateIf((_o, value) => value !== '') @Matches(idFormat) sourceId!: string;
  @IsString() @MaxLength(1024) path!: string;
}

class SimplifiedEnvironmentVariableEntry extends SimplifiedVariableValue {
  @IsIn(['VARIABLE']) kind!: 'VARIABLE';
  @ValidateIf((_o, value) => value !== '') @Matches(variableFormat) key!: string;
}

export type SimplifiedEnvironmentEntry =
  | SimplifiedEnvironmentSetEntry
  | SimplifiedEnvironmentFileEntry
  | SimplifiedEnvironmentVariableEntry;

export class SimplifiedStart {
  @ValidateIf((_o, value) => value !== undefined) @IsBoolean() workspaceRebuild?: boolean;
  @ValidateIf((_o, v) => v !== undefined)
  @IsArray()
  @ArrayMaxSize(20)
  @IsObject({ each: true })
  @ValidateNested({ each: true })
  @Type(() => SimplifiedSource)
  sources?: SimplifiedSource[];
  @ValidateIf((_o, v) => v !== undefined)
  @IsObject()
  @ValidateNested()
  @Type(() => SimplifiedExecution)
  execution?: SimplifiedExecution;
  @ValidateIf((_o, v) => v !== undefined)
  @IsObject()
  @ValidateNested()
  @Type(() => SimplifiedRelease)
  release?: SimplifiedRelease;
  @ValidateIf((_o, v) => v !== undefined)
  @IsArray()
  @ArrayMaxSize(20)
  @IsObject({ each: true })
  @ValidateNested({ each: true })
  @Type(() => SimplifiedArtifactInput)
  artifacts?: SimplifiedArtifactInput[];
  @ValidateIf((_o, v) => v !== undefined)
  @IsArray()
  @ArrayMaxSize(40)
  @IsObject({ each: true })
  @ValidateNested({ each: true })
  @Type(() => SimplifiedEnvironmentEntryType, {
    discriminator: {
      property: 'kind',
      subTypes: [
        { name: 'SET', value: SimplifiedEnvironmentSetEntry },
        { name: 'FILE', value: SimplifiedEnvironmentFileEntry },
        { name: 'VARIABLE', value: SimplifiedEnvironmentVariableEntry },
      ],
    },
    keepDiscriminatorProperty: true,
  })
  environmentEntries?: SimplifiedEnvironmentEntry[];
  @ValidateIf((_o, v) => v !== undefined) @IsUUID() environmentSetId?: string;
  @ValidateIf((_o, v) => v !== undefined)
  @IsArray()
  @ArrayMaxSize(100)
  @IsObject({ each: true })
  @ValidateNested({ each: true })
  @Type(() => SimplifiedVariable)
  variables?: SimplifiedVariable[];
  @ValidateIf((_o, v) => v !== undefined)
  @IsObject()
  @ValidateNested()
  @Type(() => SimplifiedDotenv)
  dotenv?: SimplifiedDotenv;
}

export function simplifiedEnvironmentEntries(
  start: SimplifiedStart = {},
): SimplifiedEnvironmentEntry[] {
  return (
    start.environmentEntries ?? [
      ...(start.dotenv ? [{ kind: 'FILE' as const, ...start.dotenv }] : []),
      ...(start.environmentSetId
        ? [{ kind: 'SET' as const, environmentSetId: start.environmentSetId }]
        : []),
      ...(start.variables ?? []).map(({ key, value, credentialId }) => ({
        kind: 'VARIABLE' as const,
        key,
        ...(value !== undefined && { value }),
        ...(credentialId !== undefined && { credentialId }),
      })),
    ]
  );
}

export class SimplifiedFinishImage {
  @Matches(idFormat) id!: string;
  @IsString() @MaxLength(255) name!: string;
  @ValidateIf((_o, v) => v !== undefined) @IsUUID() artifactDefinitionId?: string;
  @IsIn(['BUILT_IN', 'WORKSPACE', 'REGISTRY']) source!: 'BUILT_IN' | 'WORKSPACE' | 'REGISTRY';
  @ValidateIf((_o, v) => v !== undefined) @IsString() @Length(1, 512) reference?: string;
  @ValidateIf((_o, v) => v !== undefined) @IsUUID() registryId?: string;
  @ValidateIf((_o, v) => v !== undefined) @Matches(idFormat) buildNodeId?: string;
  @ValidateIf((_o, v) => v !== undefined) @IsString() @Length(1, 1024) composePath?: string;
  @ValidateIf((_o, v) => v !== undefined) @IsUUID() composeArtifactDefinitionId?: string;
}

const workspaceRetentionPolicies = ['ALWAYS_CLEAN', 'KEEP_ON_FAILURE', 'ALWAYS_KEEP'] as const;
export type WorkspaceRetentionPolicy = (typeof workspaceRetentionPolicies)[number];

export class SimplifiedArtifactOutput {
  @IsUUID() artifactDefinitionId!: string;
  @ValidateIf((_o, v) => v !== undefined) @Matches(idFormat) buildNodeId?: string;
  @ValidateIf((_o, v) => v !== undefined) @IsUUID() pushRegistryId?: string;
  @ValidateIf((_o, v) => v !== undefined) @IsString() @Length(1, 255) pushRepository?: string;
}

export class SimplifiedFinish {
  @ValidateIf((_o, v) => v !== undefined)
  @IsIn(workspaceRetentionPolicies)
  workspaceRetention?: WorkspaceRetentionPolicy;

  @ValidateIf((_o, v) => v !== undefined)
  @IsArray()
  @ArrayMaxSize(20)
  @IsObject({ each: true })
  @ValidateNested({ each: true })
  @Type(() => SimplifiedArtifactOutput)
  artifacts?: SimplifiedArtifactOutput[];

  /** Historical fields accepted so published graphs and unedited drafts remain usable. */
  @ValidateIf((_o, v) => v !== undefined) @IsBoolean() saveWorkspace?: boolean;
  @ValidateIf((_o, v) => v !== undefined) @IsUUID() workspaceDefinitionId?: string;
  @ValidateIf((_o, v) => v !== undefined)
  @IsArray()
  @ArrayMaxSize(20)
  @ArrayUnique()
  @IsUUID(undefined, { each: true })
  pathArtifactDefinitionIds?: string[];
  @ValidateIf((_o, v) => v !== undefined)
  @IsArray()
  @ArrayMaxSize(20)
  @IsObject({ each: true })
  @ValidateNested({ each: true })
  @Type(() => SimplifiedFinishImage)
  images?: SimplifiedFinishImage[];
  @ValidateIf((_o, v) => v !== undefined)
  @IsIn(['ACTIVATED', 'HEALTHY'])
  requireRelease?: 'ACTIVATED' | 'HEALTHY';
}

const imageComponent = /^[a-z0-9]+(?:(?:[._]|__|-+)[a-z0-9]+)*$/;
const imageHost = /^[a-z0-9]+(?:[.-][a-z0-9]+)*(?::[0-9]{1,5})?$/;

export function simplifiedImageName(value: string) {
  const name = value.trim().toLowerCase();
  const parts = name.split('/');
  return name.length <= 255 &&
    parts.every(
      (part, index) =>
        imageComponent.test(part) || (index === 0 && parts.length > 1 && imageHost.test(part)),
    )
    ? name
    : undefined;
}

function isImageRepository(value: string) {
  return value.length <= 255 && value.split('/').every((part) => imageComponent.test(part));
}

export function simplifiedReleaseImages(
  finish: SimplifiedFinish,
  release: SimplifiedRelease,
): SimplifiedFinishImage[] {
  const images = finish.images ?? [];
  const ids = release.imageIds ?? (release.imageId ? [release.imageId] : []);
  if (!ids.length) return images.length === 1 ? images : [];
  const selected = ids.map((id) => images.find((image) => image.id === id));
  return selected.every((image): image is SimplifiedFinishImage => Boolean(image)) ? selected : [];
}

export function simplifiedComposeImageVariable(id: string) {
  return 'VEYOPS_IMAGE_' + id.toUpperCase().replaceAll('-', '_');
}

export function simplifiedRelativePath(path?: string) {
  return normalizeRelativePath(path?.trim() || '.');
}

export function simplifiedSourceDirectory(cloneUrl: string) {
  const safeUrl = new URL(httpCloneUrl(cloneUrl));
  let name: string;
  try {
    name = decodeURIComponent(safeUrl.pathname.replace(/\/+$/, '').split('/').at(-1) ?? '').replace(
      /\.git$/i,
      '',
    );
  } catch {
    throw new BadRequestException('无法从仓库地址生成检出目录');
  }
  if (!name.trim() || name === '.' || name.includes('/') || /^\.(git|veyops)$/i.test(name))
    throw new BadRequestException('无法从仓库地址生成安全的检出目录');
  return normalizeRelativePath(name);
}

export function legacySimplifiedSourceDirectory(cloneUrl: string, parentDirectory: string) {
  const parent = simplifiedRelativePath(parentDirectory);
  if (parent.split('/').some((part) => /^\.(git|veyops)$/i.test(part)))
    throw new BadRequestException('检出父目录包含 Git 或平台保留名称');
  return posix.join(parent, simplifiedSourceDirectory(cloneUrl));
}

export function simplifiedGitRefValid(ref: SimplifiedGitRef) {
  switch (ref.kind) {
    case 'COMMIT':
      return shaFormat.test(ref.value);
    case 'BRANCH':
    case 'TAG':
      return isGitBranchName(ref.value);
    default:
      return false;
  }
}

export function isSimplifiedCanvasNode(canvas: GraphCanvas, node?: GraphNode) {
  return (canvas.model ?? node?.model) === 'FLOW_V2';
}

const obsoleteFields = [
  'contract',
  'buildLocation',
  'sameHostRelease',
  'declaredPorts',
  'moduleId',
  'moduleVersion',
  'inputDefaults',
  'environmentDefaults',
  'inputs',
  'outputs',
  'environmentSet',
  'registerArtifacts',
  'loadEnvironment',
] as const;
const obsoleteActionFields = {
  checkout: ['repositoryId', 'mode', 'branch', 'tag', 'commitSha'],
  shell: ['serverId', 'location', 'params', 'outputs', 'artifacts', 'artifactPath'],
  build: [
    'repositoryId',
    'branch',
    'commitSha',
    'buildLocation',
    'buildImage',
    'artifactType',
    'outputPath',
    'artifacts',
    'registryId',
    'imageRepository',
    'dependencies',
  ],
  deploy: ['deployPath', 'artifactPath', 'composeSource'],
  approval: ['releaseNodeId', 'buildNodeId'],
} as const;

function nodeIssue(node: GraphNode, fieldId: string, message: string, flowId?: string): never {
  throw new GraphCompileError({
    flowId: flowId ?? (node.type === 'START' ? node.id : undefined),
    nodeId: node.id,
    fieldId,
    fieldSection: 'execution',
    severity: 'ERROR',
    message: `「${node.name}」 · ${message}`,
  });
}

export function validateSimplifiedCanvas(canvas: GraphCanvas) {
  for (const node of [...canvas.nodes, ...canvas.templates]) {
    if (!isSimplifiedCanvasNode(canvas, node)) continue;
    for (const field of obsoleteFields) {
      if (node[field] !== undefined)
        nodeIssue(node, field, '新流程使用开始配置和结尾核对规则，请移除旧字段');
    }
    for (const [section, fields] of Object.entries(obsoleteActionFields)) {
      const config = node[section as keyof typeof obsoleteActionFields];
      if (!config) continue;
      for (const field of fields)
        if (Reflect.get(config, field) !== undefined)
          nodeIssue(node, section + '.' + field, '请在开始节点配置运行资源，在结束节点配置交付');
    }
    if (node.start !== undefined && node.type !== 'START')
      nodeIssue(node, 'start', '仅开始节点可配置运行资源');
    if (
      node.start?.environmentEntries !== undefined &&
      (node.start.dotenv !== undefined ||
        node.start.environmentSetId !== undefined ||
        node.start.variables !== undefined)
    )
      nodeIssue(node, 'start.environmentEntries', '请统一使用环境变量列表，移除旧来源字段');
    if (node.finish !== undefined && node.type !== 'END')
      nodeIssue(node, 'finish', '仅结束节点可配置交付结果');
  }
  for (const endpoint of canvas.endpoints) {
    const start = canvas.nodes.find(({ id }) => id === endpoint.startId);
    if (!start || !isSimplifiedCanvasNode(canvas, start)) continue;
    for (const field of [
      'inputBindings',
      'outputBindings',
      'environmentBindings',
      'serviceId',
      'edgeSelections',
    ] as const) {
      if (endpoint[field] === undefined) continue;
      nodeIssue(start, field, '执行流通过控制连线决定步骤顺序，请移除旧绑定');
    }
  }
}

function safeRelative(node: GraphNode, id: string, value: string | undefined, flowId: string) {
  try {
    return simplifiedRelativePath(value);
  } catch {
    return nodeIssue(node, id, '请填写不含父级跳转的相对路径', flowId);
  }
}

export function validateSimplifiedSourceDirectories(
  flow: GraphFlow,
  repositoryUrls: ReadonlyMap<string, string>,
) {
  const start = flow.nodes.find(({ type }) => type === 'START')!;
  const directories = new Map<string, SimplifiedSource[]>();
  for (const source of start.start?.sources ?? []) {
    const url = source.repositoryId && repositoryUrls.get(source.repositoryId);
    if (!url) continue;
    let directory: string;
    try {
      directory = simplifiedSourceDirectory(url);
    } catch {
      nodeIssue(
        start,
        'start.sources.' + source.id + '.repositoryId',
        '无法生成安全的检出目录',
        flow.id,
      );
    }
    const key = directory.toLowerCase();
    directories.set(key, [...(directories.get(key) ?? []), source]);
  }
  const collisions = [...directories].flatMap(([directory, sources]): GraphDiagnostic[] =>
    sources.length < 2
      ? []
      : sources.map(({ id }) => ({
          flowId: flow.id,
          nodeId: start.id,
          fieldId: 'start.sources.' + id + '.repositoryId',
          fieldSection: 'execution',
          severity: 'ERROR',
          message: `「${start.name}」 · 源码目录「${directory}」重名，请选择不同的仓库`,
        })),
  );
  if (collisions.length) throw new GraphCompileError(collisions[0]!, collisions);
}

const workspaceActions = new Set(['CHECKOUT', 'SHELL', 'CHECK', 'BUILD']);

export function simplifiedUsesWorkspace(nodes: readonly GraphNode[]) {
  return nodes.some(({ type }) => workspaceActions.has(type));
}

export function simplifiedArtifactBindings(flow: GraphFlow) {
  return flow.nodes.find(({ type }) => type === 'START')?.start?.artifacts ?? [];
}

function usesSimplifiedArtifactDeclarations(nodes: readonly GraphNode[]) {
  return nodes.some(
    ({ start, finish }) => start?.artifacts !== undefined || finish?.artifacts !== undefined,
  );
}

export function simplifiedWorkspaceInput(flow: GraphFlow): GraphField | undefined {
  const start = flow.nodes.find(({ type }) => type === 'START');
  const end = flow.nodes.find(({ type }) => type === 'END');
  const builds = new Set(flow.nodes.filter((n) => n.type === 'BUILD').map((n) => n.id));
  const buildEntry =
    builds.size > 0 &&
    (start?.start?.workspaceRebuild ||
      flow.edges.some((edge) => edge.to === end?.id && builds.has(edge.from)));
  if (
    flow.model !== 'FLOW_V2' ||
    (usesSimplifiedArtifactDeclarations(flow.nodes) && !buildEntry) ||
    flow.nodes.some(({ type }) =>
      ['DEPLOY_ARTIFACT', 'ROLLBACK_ARTIFACT', 'SOURCE_REVIEW'].includes(type),
    ) ||
    !flow.nodes.some(({ type }) => ['BUILD', 'SHELL', 'CHECK'].includes(type))
  )
    return undefined;
  return {
    id: 'workspaceArtifactId',
    name: '历史目录',
    type: 'ARTIFACT',
    required: flow.nodes.some(({ type }) => type === 'CHECKOUT') && !start?.start?.sources?.length,
    acceptedArtifactTypes: ['DIRECTORY'],
  };
}

export function simplifiedWorkspaceRetention(finish: SimplifiedFinish): WorkspaceRetentionPolicy {
  if (finish.workspaceRetention) return finish.workspaceRetention;
  if (finish.saveWorkspace === true) return 'ALWAYS_KEEP';
  if (finish.saveWorkspace === false) return 'ALWAYS_CLEAN';
  return 'KEEP_ON_FAILURE';
}

export function simplifiedEffectiveFinish(
  nodes: readonly GraphNode[],
  finish: SimplifiedFinish,
  usesExistingArtifact: boolean,
): SimplifiedFinish {
  return usesExistingArtifact && !simplifiedUsesWorkspace(nodes)
    ? {
        saveWorkspace: false,
        workspaceRetention: simplifiedWorkspaceRetention(finish),
        requireRelease: finish.requireRelease,
      }
    : finish;
}

export function simplifiedTriggerArtifactInput(flow?: GraphFlow): GraphField | undefined {
  if (
    flow?.model !== 'FLOW_V2' ||
    flow.nodes.find(({ type }) => type === 'START')?.start?.release?.artifactSource !==
      'RUN_PARAMETER'
  )
    return undefined;
  return { id: 'artifactId', name: '发布产物', type: 'ARTIFACT', required: true };
}

export function simplifiedTriggerArtifactInputs(flow?: GraphFlow): GraphField[] {
  if (flow?.model !== 'FLOW_V2') return [];
  const legacy = simplifiedTriggerArtifactInput(flow);
  const workspace = simplifiedWorkspaceInput(flow);
  return [
    ...(legacy ? [legacy] : []),
    ...(workspace && !workspace.required && usesSimplifiedArtifactDeclarations(flow.nodes)
      ? [workspace]
      : []),
    ...simplifiedArtifactBindings(flow).flatMap((input) =>
      input.source === 'RUN_PARAMETER'
        ? [
            {
              id: simplifiedArtifactParameterKey(input),
              name: input.key ? '产物版本 · ' + input.key : '产物版本',
              type: 'ARTIFACT' as const,
              required: true,
            },
          ]
        : [],
    ),
  ];
}

const simpleActions = new Set([
  'START',
  'END',
  'CHECKOUT',
  'SHELL',
  'CHECK',
  'BUILD',
  'SOURCE_REVIEW',
  'LOG',
  'DELAY',
  'CONDITION',
  'SWITCH',
  'PARALLEL',
  'JOIN',
]);

export function assertSimplifiedCommandContract(flow: GraphFlow, nodes = flow.nodes) {
  const start = nodes.find(({ type }) => type === 'START')!;
  const end = nodes.find(({ type }) => type === 'END')!;
  const issueAtStart = (field: string, message: string) =>
    nodeIssue(start, field, message, flow.id);
  const issueAtEnd = (field: string, message: string) => nodeIssue(end, field, message, flow.id);
  const { release } = start.start ?? {};
  const finish = end.finish ?? {};
  for (const [field, value] of Object.entries(release ?? {})) {
    if (field !== 'serviceId' && value !== undefined)
      issueAtStart(`start.release.${field}`, '在「引用产物」设置来源，发布仅关联项目服务');
  }
  if (release && !release.serviceId)
    issueAtStart('start.release.serviceId', '请选择发布的项目服务');
  for (const field of [
    'saveWorkspace',
    'workspaceDefinitionId',
    'pathArtifactDefinitionIds',
    'images',
    'requireRelease',
  ] as const) {
    if (finish[field] !== undefined)
      issueAtEnd(`finish.${field}`, '请使用工作区保留策略、统一的产物登记和命令执行结果');
  }
  const managed = nodes.find(({ type }) =>
    ['DEPLOY_ARTIFACT', 'ROLLBACK_ARTIFACT', 'APPROVAL', 'HEALTH_CHECK'].includes(type),
  );
  if (managed)
    nodeIssue(managed, 'operation', '请移除旧受管发布节点，使用命令节点设置部署和检查', flow.id);
}

function validateArtifactDeclarations(flow: GraphFlow, ordered: GraphNode[]) {
  assertSimplifiedCommandContract(flow, ordered);
  const start = ordered[0]!;
  const end = ordered.at(-1)!;
  const issueAtStart = (field: string, message: string) =>
    nodeIssue(start, field, message, flow.id);
  const issueAtEnd = (field: string, message: string) => nodeIssue(end, field, message, flow.id);
  const artifacts = start.start?.artifacts ?? [];
  const finish = end.finish ?? {};
  const workspace = simplifiedUsesWorkspace(ordered);
  const keys = new Set<string>();
  const inputsByDefinition = new Map<string, string | undefined>();
  for (const [
    index,
    { artifactDefinitionId, key, source = 'CURRENT', artifactId },
  ] of artifacts.entries()) {
    const field = `start.artifacts.${index}`;
    if (key !== undefined) {
      if (!artifactKeyFormat.test(key) || keys.has(key))
        issueAtStart(
          `${field}.key`,
          '旧产物变量标识须以大写字母开头，可包含大写字母、数字和下划线，且不可重复',
        );
      keys.add(key);
    }
    if (
      inputsByDefinition.has(artifactDefinitionId) &&
      (!key || !inputsByDefinition.get(artifactDefinitionId))
    )
      issueAtStart(`${field}.artifactDefinitionId`, '同一执行流只能引用此产物一次');
    inputsByDefinition.set(artifactDefinitionId, key);
    if (source === 'CURRENT' && !workspace)
      issueAtStart(`${field}.source`, '引用本次产物需要执行工作区动作');
    if ((source === 'FIXED') !== Boolean(artifactId))
      issueAtStart(
        `${field}.artifactId`,
        source === 'FIXED' ? '请选择固定的产物版本' : '只有固定版本来源可设置产物版本',
      );
  }

  const definitions = new Set<string>();
  for (const [index, artifact] of (finish.artifacts ?? []).entries()) {
    const field = `finish.artifacts.${index}`;
    if (!workspace) issueAtEnd(`${field}.artifactDefinitionId`, '登记本次产物需要执行工作区动作');
    if (definitions.has(artifact.artifactDefinitionId))
      issueAtEnd(`${field}.artifactDefinitionId`, '同一产物只需登记一次');
    definitions.add(artifact.artifactDefinitionId);
    if (
      artifact.buildNodeId &&
      !ordered.some(
        (node) =>
          node.id === artifact.buildNodeId && node.type === 'BUILD' && node.build?.dockerfilePath,
      )
    )
      issueAtEnd(`${field}.buildNodeId`, '请选择此流中产生该镜像的 Dockerfile 构建节点');
    if (
      artifact.pushRepository !== undefined &&
      (!artifact.pushRegistryId || !isImageRepository(artifact.pushRepository))
    )
      issueAtEnd(
        `${field}.pushRepository`,
        '请选择镜像仓库并填写不含地址、标签和 Digest 的仓库路径',
      );
  }
}

export function validateSimplifiedFlow(flow: GraphFlow, ordered: GraphNode[]) {
  const start = ordered[0]!;
  const config = start.start ?? {};
  const report = (id: string, message: string) => nodeIssue(start, id, message, flow.id);
  validateArtifactDeclarations(flow, ordered);
  const sources = config.sources ?? [];
  const sourceIds = new Set<string>();
  for (const source of sources) {
    if (sourceIds.has(source.id)) report('start.sources.' + source.id, '源码标识不能重复');
    sourceIds.add(source.id);
    if (!source.repositoryId)
      report('start.sources.' + source.id + '.repositoryId', '请选择项目仓库');
    if (source.ref && !simplifiedGitRefValid(source.ref))
      report('start.sources.' + source.id + '.ref', '请选择有效的分支、标签或完整提交 SHA');
  }
  const checkouts = ordered.filter(({ type }) => type === 'CHECKOUT');
  if (checkouts.length && !sources.length) report('start.sources', '请配置代码拉取使用的项目仓库');
  if (checkouts.length > 1)
    nodeIssue(
      checkouts[1]!,
      'operation',
      '一次运行只需一个代码拉取动作，它会检出开始节点配置的仓库',
      flow.id,
    );
  if (sources.length && !checkouts.length)
    report('start.sources', '请添加代码拉取动作以检出配置的仓库');

  const declaredVariables = new Map<string, boolean>();
  for (const [index, entry] of simplifiedEnvironmentEntries(config).entries()) {
    const field = 'start.environmentEntries.' + index;
    if (entry.kind === 'FILE') {
      const prefix = config.environmentEntries ? field : 'start.dotenv';
      if (!sourceIds.has(entry.sourceId)) report(prefix + '.sourceId', '请选择变量文件的源码项');
      try {
        environmentFilePath(entry.path);
      } catch {
        report(prefix + '.path', '请填写仓库内的相对文件路径');
      }
    } else if (entry.kind === 'SET') {
      if (!entry.environmentSetId) report(field + '.environmentSetId', '请选择项目变量集合');
    } else if (entry.kind === 'VARIABLE') {
      const { key, value, credentialId } = entry;
      const prefix = config.environmentEntries ? field : 'start.variables.' + key;
      if (!safeGraphEnvironmentKey(key))
        report(config.environmentEntries ? prefix + '.key' : prefix, '变量名不合法或已保留');
      if (!config.environmentEntries && declaredVariables.has(key))
        report(prefix, '变量名不能重复');
      if ((value === undefined) === (credentialId === undefined))
        report(prefix, '请填写普通值或选择一项凭据');
      if (value !== undefined && (value.includes('\0') || redactTaskLog(value) !== value))
        report(prefix, '普通值包含不支持的字符或明文凭据，请使用凭据引用存放敏感值');
      declaredVariables.set(key, !credentialId);
    }
  }

  if (config.execution?.serverId && config.execution.serverIds)
    report('start.execution.serverId', '请使用一组固定执行服务器');
  if (config.execution?.serverIds?.length === 0)
    report('start.execution.serverId', '请至少选择一台固定执行服务器');
  for (const node of ordered) {
    if (!simpleActions.has(node.type))
      nodeIssue(node, 'operation', '当前简化流程尚未支持此动作', flow.id);
    const parameter =
      node.condition?.parameterKey ?? node.branch?.parameterKey ?? node.switch?.parameterKey;
    if (parameter && !declaredVariables.get(parameter))
      nodeIssue(node, 'parameterKey', '分支条件须选择开始节点的普通变量', flow.id);
    if (node.type === 'BUILD') {
      safeRelative(node, 'build.repoPath', node.build?.repoPath, flow.id);
      if (node.build?.dockerfilePath) {
        if (safeRelative(node, 'build.dockerfilePath', node.build.dockerfilePath, flow.id) === '.')
          nodeIssue(node, 'build.dockerfilePath', '请选择构建目录下的 Dockerfile', flow.id);
      } else if (!node.build?.buildCommand?.trim() && !node.build?.installCommand?.trim())
        nodeIssue(node, 'build.buildCommand', '请填写构建命令', flow.id);
    }
    if (node.type === 'SHELL' || node.type === 'CHECK') {
      safeRelative(node, 'shell.directory', node.shell?.directory, flow.id);
      if (!node.shell?.command?.trim()) nodeIssue(node, 'shell.command', '请填写执行命令', flow.id);
    }
    if (node.type === 'SOURCE_REVIEW' && !sources.length)
      nodeIssue(node, 'operation', '源码审核需要开始节点的仓库', flow.id);
  }
}
