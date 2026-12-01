import {
  effectiveNodeType,
  graphNodeLabels,
  isReleaseNode,
  type GraphArtifactType,
  type GraphEnvironmentSetSummary,
  type GraphField,
  type GraphFlow,
  type GraphNode,
} from './execution-graph-definition';

export const simplifiedModel = 'FLOW_V2' as const;

export type SimplifiedGitRef = { kind: 'BRANCH' | 'TAG' | 'COMMIT'; value: string };

export interface SimplifiedSource {
  id: string;
  repositoryId?: string;
  ref?: SimplifiedGitRef;
}

export interface SimplifiedExecution {
  serverId?: string;
  serverIds?: string[];
}

export interface SimplifiedRelease {
  serviceId?: string;
  artifactSource?: 'RUN_PARAMETER';
  artifactId?: string;
  artifactDefinitionId?: string;
  pathArtifactDefinitionId?: string;
  composeArtifactDefinitionId?: string;
  allowArtifactOverride?: boolean;
  useUpstreamArtifact?: boolean;
  upstreamArtifactName?: string;
  imageId?: string;
  imageIds?: string[];
  compose?: { sourceId?: string; path: string };
}

export interface SimplifiedVariable {
  key: string;
  value?: string;
  credentialId?: string;
}

export type SimplifiedEnvironmentEntry =
  | { kind: 'SET'; environmentSetId: string }
  | { kind: 'FILE'; sourceId: string; path: string }
  | ({ kind: 'VARIABLE' } & SimplifiedVariable);

export interface SimplifiedStart {
  sources?: SimplifiedSource[];
  execution?: SimplifiedExecution;
  release?: SimplifiedRelease;
  environmentEntries?: SimplifiedEnvironmentEntry[];
  environmentSetId?: string;
  variables?: SimplifiedVariable[];
  dotenv?: { sourceId: string; path: string };
}

export function simplifiedEnvironmentEntries(
  start?: SimplifiedStart,
): SimplifiedEnvironmentEntry[] {
  return (
    start?.environmentEntries ?? [
      ...(start?.dotenv ? [{ kind: 'FILE' as const, ...start.dotenv }] : []),
      ...(start?.environmentSetId
        ? [{ kind: 'SET' as const, environmentSetId: start.environmentSetId }]
        : []),
      ...(start?.variables ?? []).map(({ key, value, credentialId }) => ({
        kind: 'VARIABLE' as const,
        key,
        value,
        credentialId,
      })),
    ]
  );
}

export function simplifiedEnvironmentPatch(environmentEntries: SimplifiedEnvironmentEntry[]) {
  return {
    environmentEntries,
    environmentSetId: undefined,
    dotenv: undefined,
    variables: undefined,
  };
}

export const workspaceRetentionLabels = {
  ALWAYS_CLEAN: '始终清理',
  KEEP_ON_FAILURE: '失败时保留',
  ALWAYS_KEEP: '始终保留',
} as const;

export type SimplifiedWorkspaceRetention = keyof typeof workspaceRetentionLabels;

export interface SimplifiedFinish {
  workspaceRetention?: SimplifiedWorkspaceRetention;
  saveWorkspace?: boolean;
  workspaceDefinitionId?: string;
  pathArtifactDefinitionIds?: string[];
  images?: SimplifiedFinishImage[];
  requireRelease?: 'ACTIVATED' | 'HEALTHY';
}

export function simplifiedWorkspaceRetention(
  finish: SimplifiedFinish,
): SimplifiedWorkspaceRetention {
  return (
    finish.workspaceRetention ??
    (finish.saveWorkspace === true
      ? 'ALWAYS_KEEP'
      : finish.saveWorkspace === false
        ? 'ALWAYS_CLEAN'
        : 'KEEP_ON_FAILURE')
  );
}

export function simplifiedPathArtifactIds(finish?: SimplifiedFinish) {
  return [
    ...new Set([
      ...(finish?.workspaceDefinitionId ? [finish.workspaceDefinitionId] : []),
      ...(finish?.pathArtifactDefinitionIds ?? []),
    ]),
  ];
}

export interface SimplifiedFinishImage {
  id: string;
  name: string;
  artifactDefinitionId?: string;
  source: 'BUILT_IN' | 'WORKSPACE' | 'REGISTRY';
  reference?: string;
  registryId?: string;
  composePath?: string;
  composeArtifactDefinitionId?: string;
  buildNodeId?: string;
}

export function simplifiedTarget(start?: SimplifiedStart) {
  const execution = start?.execution;
  const serverIds = execution?.serverIds ?? (execution?.serverId ? [execution.serverId] : []);
  return serverIds.length ? { serverIds } : undefined;
}

export function simplifiedComposeImageVariable(id: string) {
  return 'VEYOPS_IMAGE_' + id.toUpperCase().replace(/-/g, '_');
}

export const simplifiedActions = [
  'CHECKOUT',
  'SHELL',
  'CHECK',
  'BUILD',
  'DEPLOY_ARTIFACT',
  'ROLLBACK_ARTIFACT',
  'HEALTH_CHECK',
  'APPROVAL',
  'SOURCE_REVIEW',
  'DELAY',
] as const;

export type SimplifiedAction = (typeof simplifiedActions)[number];

export const simplifiedNodeGroups = [
  { name: '常用节点', types: ['START', 'END', 'CHECKOUT', 'SHELL', 'BUILD', 'DEPLOY_ARTIFACT'] },
  { name: '流程控制', types: ['CONDITION', 'SWITCH', 'PARALLEL', 'JOIN', 'DELAY'] },
  { name: '检查', types: ['CHECK'] },
  { name: '审核与发布', types: ['SOURCE_REVIEW', 'APPROVAL', 'HEALTH_CHECK', 'ROLLBACK_ARTIFACT'] },
] as const;

export function graphPaletteGroups(context: 'project' | 'operation-plan') {
  if (context === 'project') return simplifiedNodeGroups;
  const primary: GraphNode['type'][] = ['START', 'END', 'SHELL', 'CONDITION', 'CHECK'];
  const groups = simplifiedNodeGroups
    .map(({ name, types }, index) => ({
      name: index === 0 ? '构建与部署' : name,
      types: types.filter((type) => !primary.includes(type)),
    }))
    .filter(({ types }) => types.length);
  return [{ name: '常用节点', types: primary }, ...groups] as const;
}

export function isSimplifiedAction(type: GraphNode['type']): type is SimplifiedAction {
  return simplifiedActions.some((action) => action === type);
}

export function simplifiedNodeLabel(type: GraphNode['type']) {
  if (type === 'SHELL') return '执行命令';
  if (type === 'APPROVAL') return '发布审批';
  return graphNodeLabels[type];
}

export const simplifiedConditionField = 'conditionValue';
export const simplifiedWorkspaceArtifactField = 'workspaceArtifactId';

export function isNativeDockerBuild(node: GraphNode) {
  return effectiveNodeType(node) === 'BUILD' && Boolean(node.build?.dockerfilePath?.trim());
}

export function producesWorkspace(node: GraphNode) {
  return ['CHECKOUT', 'SHELL', 'CHECK', 'BUILD'].includes(effectiveNodeType(node));
}

export function simplifiedWorkspaceInput(flow: GraphFlow): GraphField | undefined {
  if (
    flow.model !== simplifiedModel ||
    flow.nodes.some((node) => isReleaseNode(node) || effectiveNodeType(node) === 'SOURCE_REVIEW') ||
    !flow.nodes.some((node) => ['BUILD', 'SHELL', 'CHECK'].includes(effectiveNodeType(node)))
  )
    return;
  const start = flow.nodes.find(({ type }) => type === 'START');
  return {
    id: simplifiedWorkspaceArtifactField,
    name: '历史目录',
    type: 'ARTIFACT',
    required:
      flow.nodes.some((node) => effectiveNodeType(node) === 'CHECKOUT') &&
      !start?.start?.sources?.length,
    acceptedArtifactTypes: ['DIRECTORY'],
  };
}

export function simplifiedReleaseInput(
  flow: GraphFlow,
  type?: GraphArtifactType,
): GraphField | undefined {
  const release = flow.nodes.find(({ type }) => type === 'START')?.start?.release;
  const action = flow.nodes.find(isReleaseNode);
  const runtimeArtifact = release?.artifactSource === 'RUN_PARAMETER';
  if ((!release?.allowArtifactOverride && !runtimeArtifact) || !action) return;
  const kinds = simplifiedReleaseKinds(action.deploy?.method);
  if (type && !kinds.includes(type)) return;
  return {
    id: 'artifactId',
    name: '已登记产物',
    type: 'ARTIFACT',
    required: runtimeArtifact || Boolean(release?.useUpstreamArtifact),
    defaultValue: release?.artifactId,
    acceptedArtifactTypes: kinds,
  };
}

export function simplifiedReleaseKinds(method?: 'FILE' | 'COMPOSE'): GraphArtifactType[] {
  return method === 'COMPOSE' ? ['DOCKER_IMAGE'] : ['FILE', 'DIRECTORY'];
}

export interface SimplifiedPublicPlan {
  location: 'MANAGER' | 'TARGET';
  serverId?: string;
  serverName?: string;
  sources: {
    id: string;
    repositoryId: string;
    repositoryName?: string;
    commitSha: string;
    ref?: string;
    branch?: string;
    tag?: string;
    path: string;
  }[];
  finish: SimplifiedFinish;
  environmentEntries?: (
    | ({ kind: 'SET' } & GraphEnvironmentSetSummary)
    | { kind: 'FILE'; repositoryId: string; commitSha: string; path: string }
    | { kind: 'VARIABLE'; key: string; isSecret: boolean }
  )[];
  workspaceRetention?: SimplifiedWorkspaceRetention | 'PERSISTENT' | 'RUN' | 'OFF';
  workspaceState?: 'PENDING_CLEANUP' | 'CLEANED' | 'RETAINED';
  pathArtifacts?: {
    id: string;
    name: string;
    kind: 'FILE' | 'DIRECTORY';
    relativePath: string;
  }[];
  imageTagVariable?: string;
  imageTag?: string;
  release?: {
    serviceId: string;
    serverIds: string[];
    artifactId?: string;
    artifactTransfer?: {
      sourceServerId?: string;
      sourceServerName?: string;
      mode: 'DIRECT_OR_MANAGER' | 'MANAGER' | 'SAME_SERVER';
    };
    contentPath?: string;
    method: string;
    image?: { id: string; name: string };
    images?: { id: string; name: string }[];
    compose?: { sourceId?: string; path: string };
  };
  workspacePath?: string;
  workspaceSource?:
    | { kind: 'NEW' }
    | {
        kind: 'HISTORICAL';
        artifactId: string;
        runId: string;
        createdAt: number;
        sizeBytes: number | null;
        sources: {
          repositoryId: string;
          ref?: string;
          commitSha: string;
          checkoutPath?: string;
        }[];
      };
  artifacts?: {
    id: string;
    displayName?: string | null;
    name: string;
    kind: string;
    checksum?: string | null;
    digest?: string | null;
    commitSha?: string | null;
    temporary?: boolean;
    lifecycleState?: 'ACTIVE' | 'CLEANING' | 'DELETED';
    imageReference?: string;
  }[];
}

export function simplifiedRuntimeInputs(flow: GraphFlow): GraphField[] {
  const artifact = simplifiedReleaseInput(flow);
  const workspace = simplifiedWorkspaceInput(flow);
  return [
    ...(workspace ? [workspace] : []),
    ...(artifact ? [artifact] : []),
    ...(flow.nodes.some((node) => {
      const comparison = node.condition ?? node.branch ?? node.switch;
      return (
        ['CONDITION', 'SWITCH'].includes(effectiveNodeType(node)) &&
        !comparison?.parameterKey &&
        !comparison?.targetFact
      );
    })
      ? [{ id: simplifiedConditionField, name: '条件值', type: 'TEXT' as const, required: false }]
      : []),
  ];
}

export function simplifiedSourceDirectory(url: string) {
  let name: string;
  try {
    const address = new URL(url);
    if (address.protocol !== 'http:' && address.protocol !== 'https:') return;
    name = decodeURIComponent(address.pathname.replace(/\/+$/, '').split('/').at(-1) ?? '').replace(
      /\.git$/i,
      '',
    );
  } catch {
    return;
  }
  if (
    !name.trim() ||
    name.includes('/') ||
    name.includes('\\') ||
    /^[a-z]:/i.test(name) ||
    name === '.' ||
    name === '..' ||
    /^\.(git|veyops)$/i.test(name) ||
    Array.from(name).some((character) => {
      const code = character.charCodeAt(0);
      return code < 32 || code === 127;
    })
  )
    return;
  return name;
}
