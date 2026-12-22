import type { GraphIssueLocation } from '../../api';
import type { SimplifiedFinish, SimplifiedStart, simplifiedModel } from './simplified-flow';

export const graphNodeLabels = {
  START: '开始',
  LOG: '记录日志',
  READ_PROPERTY: '读取节点属性',
  QUERY_METRIC: '统计指标',
  QUERY_LOGS: '查询异常日志',
  OPEN_ALERT: '创建站内告警',
  RESOLVE_ALERT: '恢复站内告警',
  NOTIFY: '发送站内通知',
  RESOURCE_ACTION: '执行资源行为',
  CONFIRM: '人工确认',
  ITERATE: '有界检查',
  CHECKOUT: '代码拉取',
  LOAD_ENV: '加载变量文件',
  SHELL: 'Shell 脚本',
  CHECK: '检查与测试',
  BUILD: '构建',
  REGISTER_ARTIFACT: '登记产物',
  SOURCE_REVIEW: '源码审核',
  DEPLOY_ARTIFACT: '部署',
  HEALTH_CHECK: '发布健康检查',
  ROLLBACK_ARTIFACT: '按产物回滚',
  CONDITION: '条件分支',
  SWITCH: '多路判断',
  DELAY: '固定延时',
  APPROVAL: '人工审批',
  PARALLEL: '并行分支',
  JOIN: '汇合',
  FLOW_CALL: '调用项目操作',
  END: '结束',
  FUNCTION: '自定义节点',
};
export type GraphOperation = Exclude<
  keyof typeof graphNodeLabels,
  'FUNCTION' | 'START' | 'END' | 'CONDITION' | 'SWITCH'
>;
export const graphOperations = Object.keys(graphNodeLabels).filter(
  (type) =>
    ![
      'FUNCTION',
      'START',
      'END',
      'CONDITION',
      'SWITCH',
      'LOG',
      'READ_PROPERTY',
      'QUERY_METRIC',
      'QUERY_LOGS',
      'OPEN_ALERT',
      'RESOLVE_ALERT',
      'NOTIFY',
      'RESOURCE_ACTION',
      'CONFIRM',
      'ITERATE',
      'REGISTER_ARTIFACT',
      'PARALLEL',
      'JOIN',
      'FLOW_CALL',
    ].includes(type),
) as GraphOperation[];
export interface GraphEdge {
  from: string;
  to: string;
  when?: 'TRUE' | 'FALSE' | 'DEFAULT' | 'SUCCESS' | 'PARTIAL_SUCCESS' | `CASE:${string}`;
}
export type GraphFieldType =
  | 'TEXT'
  | 'NUMBER'
  | 'BOOLEAN'
  | 'REPOSITORY'
  | 'GIT_REF'
  | 'GIT_FETCH_MODE'
  | 'ENVIRONMENT'
  | 'ENVIRONMENT_SET'
  | 'SERVICE'
  | 'TARGETS'
  | 'ARTIFACT'
  | 'PATH'
  | 'IMAGE'
  | 'WORKSPACE'
  | 'SOURCE'
  | 'RELEASE'
  | 'REVIEW'
  | 'REPORT'
  | 'CREDENTIAL'
  | 'VARIABLES';
export type GraphArtifactType = 'FILE' | 'DIRECTORY' | 'DOCKER_IMAGE';
export interface GraphField {
  id: string;
  name: string;
  referenceName?: string;
  exportName?: string;
  type: GraphFieldType;
  required?: boolean;
  multiple?: boolean;
  runtimeOverride?: boolean;
  purpose?: 'BUILD_TARGETS' | 'RELEASE_TARGETS';
  defaultValue?: unknown;
  selection?: 'LATEST_COMPATIBLE';
  artifactType?: GraphArtifactType;
  acceptedArtifactTypes?: GraphArtifactType[];
  source?: 'CURRENT_RUN';
  options?: (string | number | boolean)[];
  acceptedTypes?: GraphFieldType[];
}
export type GraphMissingPolicy = 'ERROR' | 'OMIT' | 'USE_DEFAULT' | 'REPOSITORY_DEFAULT';
export type GraphValueProjection =
  'WORKSPACE_PATH' | 'ARTIFACT_PATH' | 'IMAGE_NAME' | 'IMAGE_ID' | 'IMAGE_DIGEST';
export const graphProjectionLabels: Record<GraphValueProjection, string> = {
  WORKSPACE_PATH: '代码目录',
  ARTIFACT_PATH: '产物路径',
  IMAGE_NAME: '镜像名称',
  IMAGE_ID: '镜像 ID',
  IMAGE_DIGEST: '镜像 Digest',
};
export type GraphBinding = { onMissing?: GraphMissingPolicy } & (
  | { kind: 'INPUT' | 'CONTEXT' | 'NODE_INPUT'; fieldId: string }
  | { kind: 'OUTPUT'; nodeId: string; fieldId: string }
  | { kind: 'VALUE'; value: unknown }
  | { kind: 'ENVIRONMENT_KEY'; key: string }
  | { kind: 'CREDENTIAL'; credentialId: string }
  | { kind: 'AS_GIT_REF'; refKind: 'BRANCH' | 'TAG'; source: GraphBinding }
  | {
      kind: 'PROJECT_VALUE';
      source: { kind: 'OUTPUT'; nodeId: string; fieldId: string };
      projection: GraphValueProjection;
      serverId?: string;
    }
  | { kind: 'FIRST_AVAILABLE'; sources: GraphBinding[] }
);
export interface GraphCandidate {
  label: string;
  referenceName: string;
  field: GraphField;
  binding: GraphBinding;
  availability: 'ALWAYS' | 'CONDITIONAL';
  branches: string[];
}
export interface GraphStartGroup {
  id: string;
  label: string;
  primary: GraphField;
  companion?: GraphField;
}
export interface GraphNodeDirectory {
  inputs: GraphField[];
  outputs: GraphField[];
  candidates: GraphCandidate[];
  automaticInputBindings?: Record<string, GraphBinding>;
  sourceGroups?: GraphStartGroup[];
  releaseGroups?: GraphStartGroup[];
}
export interface GraphFieldSource {
  kind: string;
  nodeId?: string;
  fieldId?: string;
  key?: string;
  eventField?: string;
  transform?: 'BRANCH' | 'TAG';
}
export interface GraphFieldEvidence {
  fieldId: string;
  name: string;
  type: GraphFieldType;
  state: 'RESOLVED' | 'DEFERRED' | 'OMITTED' | 'DEFAULTED' | 'ERROR';
  source?: GraphFieldSource;
  onMissing?: GraphMissingPolicy;
  value?: unknown;
  sensitive?: boolean;
  message?: string;
}
export interface GraphModule {
  id: string;
  version: number;
  inputs: GraphField[];
  outputs: GraphField[];
}
export interface StepField {
  key: string;
  label: string;
  type: string;
  required?: boolean;
  sensitive?: boolean;
}
export interface StepDescriptor {
  type: GraphNode['type'];
  version: number;
  provider: string;
  label: string;
  editor: string;
  inputs: StepField[];
  outputs: StepField[];
  resources: string[];
  modules: string[];
  permissions: string[];
  effect: string;
  recovery: string;
  timeoutSeconds: number;
  historical?: boolean;
  unavailable?: string;
}
export type DataType = 'TEXT' | 'NUMBER' | 'BOOLEAN';
export type RuntimeRead = {
  as: string;
  from: 'STEP' | 'SYSTEM' | 'EVENT' | 'PROJECT' | 'PARAMETER';
  key: string;
  type: DataType;
  nodeId?: string;
  onMissing: 'FAIL' | 'OMIT' | 'ROUTE';
};
export type ReadEvidence = Record<
  string,
  RuntimeRead & { quality: string; value?: string | boolean | number }
>;
export type Comparison = 'EQ' | 'NE' | 'GT' | 'GTE' | 'LT' | 'LTE' | 'QUALITY';
export type ActionGrant = {
  grantId: string;
  name: string;
  purpose: 'CONTROL' | 'AUTOMATE';
  entryId?: string;
  ruleId?: string;
  ref: { kind: 'NODE' | 'NODE_GROUP'; id: string };
  typeId: string;
  count: number;
  allowed: Record<string, import('../nodes/model').Value[]>;
  capability: {
    key: string;
    version: number;
    name: string;
    fields: import('../nodes/model').Descriptor[];
    result: import('../nodes/model').Descriptor[];
    timeoutSeconds: number;
  };
};
export type ResourceAction = {
  roleId?: string;
  grantId?: string;
  timeoutSeconds: number;
  outputField?: string;
  capability: { key: string; version: number };
  parameters: import('../nodes/model').Values;
  policy?: import('../../models').NodeActionPolicy;
  target?: {
    nodeId?: string;
    groupId?: string;
    dynamic?: { groupId: string; typeId: string; tags?: string[] };
  };
};
export interface QueryGrant {
  grantId: string;
  name: string;
  purpose: 'READ' | 'LOG';
  capability: { id: string; version: number };
  nodes: { id: string; name: string }[];
  fields: { key: string; type: string; label: string; unit?: string }[];
  audience: { id: string; name: string; nodes: string[]; fields?: string[] }[];
}
export type ResourceQuery = {
  roleId?: string;
  grantId?: string;
  nodeId?: string;
  field?: string;
  level?: string;
  contains?: string;
  maxAgeSeconds?: number;
  aggregate?: 'AVG' | 'MIN' | 'MAX' | 'LAST';
  windowSeconds?: number;
  limit?: number;
};
export type ResourceSignal = {
  queryId: string;
  ruleKey: string;
  title: string;
  recipientIds?: string[];
};
export type SceneRole = {
  id: string;
  name: string;
  kind: 'NODE' | 'ENVIRONMENT';
  min: number;
  max: number;
  capability?: { id: string; version: number };
  operations: string[];
  inputs?: Record<string, string>;
  outputs?: Record<string, string>;
};
export type OperationValues = Record<string, string | boolean | number>;
export interface OperationCall {
  operationId: string;
  revision: number;
  parameters: OperationValues;
  outputs: Record<string, DataType>;
  sceneId?: string;
}
export type ProjectOperation = {
  id: string;
  name: string;
  description: string;
  projectId: string;
  version: number;
  flowId: string;
  revision: number;
  enabled: boolean;
  canRun: boolean;
  diagnostic?: string;
  allowedSources: ('MANUAL' | 'FLOW_CALL')[];
  parameters?: import('./simplified-flow').EntryParameter[] | null;
  outputs: Record<string, DataType>;
  timeoutSeconds: number;
  maxConcurrent: number;
  callerFlowIds?: string[];
  requiresScene: boolean;
  scenes?: { id: string; name: string }[];
};
export interface GraphCatalog {
  operations?: ProjectOperation[];
  sceneRoles?: SceneRole[];
  scenes?: { id: string; name: string; revision: number }[];
  queryGrants?: QueryGrant[];
  actionGrants?: ActionGrant[];
  eventFields?: Record<string, DataType>;
  projectFields?: string[];
  steps?: StepDescriptor[];
  fieldTypes: Record<GraphFieldType, string>;
  inputPresets: GraphField[];
  outputPresets: GraphField[];
  scriptInputTypes?: GraphFieldType[];
  scriptOutputTypes?: GraphFieldType[];
  contextFields?: GraphField[];
  modules: Partial<Record<GraphNode['type'], GraphModule>>;
  flows?: Record<string, { nodes: Record<string, GraphNodeDirectory> }>;
  flowTemplates?: GraphFlowTemplate[];
}
export interface GraphFlowTemplate {
  id: string;
  name: string;
  description: string;
  steps: string[];
  entries?: { name: string; steps: string[] }[];
  artifactTypes: GraphArtifactType[];
}
export interface GraphFlowExpansion {
  startId: string;
  canvas: GraphCanvas;
}
export interface GraphIssue extends GraphIssueLocation {
  flowId?: string;
  nodeId?: string;
  fieldId?: string;
  sourceNodeId?: string;
  sourceFieldId?: string;
  branchId?: string;
  edge?: GraphEdge;
  code?: string;
  severity?: 'ERROR' | 'WARNING' | 'INFO';
  message: string;
}
export interface GraphArtifactOutput {
  id?: string;
  name: string;
  referenceName?: string;
  type: GraphArtifactType;
  path?: string;
  collection?: 'WORK_DIRECTORY' | 'PATH';
  excludePaths?: string[];
  pathInput?: string;
  imageReference?: string;
  composeFilePath?: string;
  required?: boolean;
  persist?: boolean;
}
export interface StepReport {
  format: 'JUNIT' | 'COBERTURA';
  path: string;
  required?: boolean;
}
export interface StepRetry {
  safeToRepeat: true;
  count: number;
  backoffSeconds: number;
  exitCodes: number[];
}
export interface DependencyCache {
  tool: 'NPM' | 'MAVEN' | 'NUGET';
  lockFile: string;
  toolchain: string;
  maxMiB: number;
  expireDays: number;
}
export interface FlowBuildDefinition {
  dependencyCache?: DependencyCache;
  reports?: StepReport[];
  retry?: StepRetry;
  dependencies?: string[];
  repositoryId?: string;
  branch?: string;
  commitSha?: string;
  buildLocation?: 'TARGET' | 'MANAGER';
  artifactType?: 'FILE' | 'DOCKER_IMAGE';
  buildImage?: string;
  repoPath?: string;
  installCommand?: string;
  buildCommand?: string;
  outputPath?: string;
  dockerfilePath?: string;
  timeout?: number;
  imageRepository?: string;
  registryId?: string;
  artifacts?: GraphArtifactOutput[];
}
export interface FlowDeployDefinition {
  method?: 'FILE' | 'COMPOSE';
  artifactPath?: string;
  composeSource?:
    | { kind: 'ARTIFACT' }
    | { kind: 'REPOSITORY_FILE'; repositoryId: string; commitSha: string; path: string };
  deployPath?: string;
  startCommand?: string;
  stopCommand?: string;
  healthCheckCommand?: string;
  composeFilePath?: string;
}
interface GraphShell {
  reports?: StepReport[];
  retry?: StepRetry;
  command?: string;
  serverId?: string;
  timeout?: number;
  location?: 'MANAGER' | 'TARGET';
  directory?: string;
  artifactPath?: string;
  continueOnFailure?: boolean;
  params?: GraphField[];
  artifacts?: GraphArtifactOutput[];
}
export type GraphEnvironmentSet =
  | { mode: 'NONE' }
  | { mode: 'FIXED'; environmentSetId?: string }
  | { mode: 'INPUT'; fieldId?: string };

export type GraphEnvironmentSetSummary = { id: string; name: string; revision: number };

type GraphComparisonSource = { parameterKey?: string; targetFact?: 'OS' | 'PACKAGE_MANAGER' };

export type Confirmation = {
  prompt: string;
  role: 'ADMIN' | 'OPERATOR';
  timeoutSeconds: number;
  independent?: boolean;
  userIds?: string[];
};
export type Iteration = {
  maxAttempts: number;
  intervalSeconds: number;
  probe: {
    type: string;
    stepVersion: number;
    settings?: Record<string, number | string | boolean>;
  };
  items?: (number | string | boolean)[];
  key: string;
  op: Exclude<Comparison, 'QUALITY'>;
  value: string;
};
export interface GraphNode {
  resourceQuery?: ResourceQuery;
  resourceSignal?: ResourceSignal;
  operationCall?: OperationCall;
  resourceAction?: ResourceAction;
  confirmation?: Confirmation;
  iteration?: Iteration;
  reads?: RuntimeRead[];
  stepVersion?: number;
  settings?: Record<string, string | number | boolean>;
  id: string;
  type: keyof typeof graphNodeLabels;
  model?: typeof simplifiedModel;
  contract?: 'PRESET';
  buildLocation?: 'INHERIT' | 'MANAGER' | 'TARGET';
  sameHostRelease?: boolean;
  start?: SimplifiedStart;
  finish?: SimplifiedFinish;
  operation?: GraphOperation;
  inputDefaults?: Record<string, unknown>;
  environmentDefaults?: Record<string, string>;
  name: string;
  referenceName?: string;
  message?: string;
  checkout?: {
    repositoryId?: string;
    mode?: 'BRANCH' | 'TAG' | 'COMMIT';
    branch?: string;
    tag?: string;
    commitSha?: string;
    fullClone?: boolean;
  };
  shell?: GraphShell;
  loadEnvironment?: {
    envFile?: string;
    directory?: string;
    required?: boolean;
    pathRule?: { key: string; paths: Record<string, string> };
  };
  environmentSet?: GraphEnvironmentSet;
  registerArtifacts?: { artifacts?: GraphArtifactOutput[] };
  build?: FlowBuildDefinition;
  deploy?: FlowDeployDefinition;
  inputs?: GraphField[];
  outputs?: GraphField[];
  moduleId?: string;
  moduleVersion?: number;
  condition?: GraphComparisonSource & { key?: 'input' | 'commitSha'; value: string };
  branch?: GraphComparisonSource & {
    cases: { id: string; value: string; label?: string; op?: Comparison }[];
  };
  switch?: GraphComparisonSource & { key?: 'input' | 'commitSha'; cases: string[] };
  delaySeconds?: number;
  approval?: { timeoutSeconds?: number; releaseNodeId?: string; buildNodeId?: string };
  healthCheck?: { command?: string; timeoutSeconds?: number; requireHealthy?: boolean };
  flowId?: string;
  position?: { x: number; y: number };
}

export function effectiveNodeType(node: Pick<GraphNode, 'type' | 'operation'>) {
  return node.type === 'FUNCTION' ? (node.operation ?? 'SHELL') : node.type;
}

export function graphNodeTypeLabel(node: Pick<GraphNode, 'type' | 'operation'>) {
  return graphNodeLabels[effectiveNodeType(node)] ?? effectiveNodeType(node);
}

export function graphNodeFamily(node: Pick<GraphNode, 'type'>) {
  if (node.type === 'START' || node.type === 'END') return 'boundary';
  if (node.type === 'CONDITION' || node.type === 'SWITCH') return 'condition';
  return 'function';
}
export interface FlowBindings {
  serviceId?: string;
  inputBindings?: Record<string, Record<string, GraphBinding>>;
  environmentBindings?: Record<string, Record<string, GraphBinding>>;
  outputBindings?: Record<string, GraphBinding>;
  edgeSelections?: Record<string, string[]>;
}
export interface GraphFlow extends FlowBindings {
  id: string;
  name: string;
  nodes: GraphNode[];
  edges: GraphEdge[];
  model?: typeof simplifiedModel;
  compiled?: {
    presetResourceGroups?: true;
    nodes: Record<string, { inputBindings?: Record<string, GraphBinding> }>;
  };
}
export interface GraphEndpoint extends FlowBindings {
  startId: string;
  endId: string;
}
export interface GraphCanvas {
  model?: typeof simplifiedModel;
  nodes: GraphNode[];
  edges: GraphEdge[];
  endpoints: GraphEndpoint[];
  templates: GraphNode[];
}
export function graphCanvasNodeModel(
  canvas: Pick<GraphCanvas, 'model'>,
  node?: Pick<GraphNode, 'model'>,
) {
  return canvas.model ?? node?.model;
}
export interface GraphDocument {
  firstReleaseAvailable?: boolean;
  revision: number;
  publishedVersion: number | null;
  draftReviewRequired?: boolean;
  draft: { flows: GraphFlow[]; canvas?: GraphCanvas };
}
export interface GraphRun {
  operation?: {
    name: string;
    operationId: string;
    revision: number;
    source: string;
    callerProjectId?: string;
    callerFlowId?: string;
    nodeRunId?: string;
    deadlineAt: number;
  };
  batchId?: string | null;
  id: string;
  flowId: string;
  flowName: string;
  version: number;
  status: string;
  taskId?: string;
  parentRunId?: string | null;
  outputs?: Record<string, unknown>;
  createdAt: number;
  finishedAt: number | null;
}
export function graphKey(prefix: string) {
  // getRandomValues is available on the LAN HTTP test instance.
  return (
    prefix +
    '-' +
    Array.from(crypto.getRandomValues(new Uint32Array(4)), (n) =>
      n.toString(16).padStart(8, '0'),
    ).join('')
  );
}
export function sequence(nodes: GraphNode[]) {
  return { nodes, edges: nodes.slice(1).map((node, i) => ({ from: nodes[i].id, to: node.id })) };
}
export function orderedNodes(flow: GraphFlow) {
  const incoming = new Map(flow.nodes.map(({ id }) => [id, 0]));
  const outgoing = new Map<string, string[]>();
  for (const { from, to } of flow.edges) {
    if (!incoming.has(from) || !incoming.has(to)) continue;
    incoming.set(to, incoming.get(to)! + 1);
    outgoing.set(from, [...(outgoing.get(from) ?? []), to]);
  }
  const ordered: GraphNode[] = [];
  const pending = flow.nodes.filter(({ id }) => !incoming.get(id));
  const byId = new Map(flow.nodes.map((n) => [n.id, n]));
  for (const node of pending) {
    ordered.push(node);
    for (const target of outgoing.get(node.id) ?? []) {
      const left = incoming.get(target)! - 1;
      incoming.set(target, left);
      if (left === 0) pending.push(byId.get(target)!);
    }
  }
  const seen = new Set(ordered.map((n) => n.id));
  return [...ordered, ...flow.nodes.filter((n) => !seen.has(n.id))];
}

export function isDeliveryNode(node: GraphNode) {
  return effectiveNodeType(node) === 'BUILD' || isReleaseNode(node);
}

export function isReleaseNode(node: { type: string; operation?: GraphOperation }) {
  const type = node.type === 'FUNCTION' ? node.operation : node.type;
  return type === 'DEPLOY_ARTIFACT' || type === 'ROLLBACK_ARTIFACT';
}

export function graphDynamicOutlets(node: GraphNode, edges: readonly GraphEdge[]) {
  return (
    ['CONDITION', 'SWITCH', 'PARALLEL', 'ITERATE', 'CONFIRM'].includes(effectiveNodeType(node)) ||
    (isReleaseNode(node) &&
      edges.some(({ when }) => when === 'SUCCESS' || when === 'PARTIAL_SUCCESS'))
  );
}

export function branchOptions(
  node?: GraphNode,
): { value: NonNullable<GraphEdge['when']>; label: string }[] {
  if (node && effectiveNodeType(node) === 'CONFIRM')
    return [
      { value: 'CASE:CONFIRM', label: '确认' },
      { value: 'CASE:REJECT', label: '拒绝' },
      { value: 'CASE:TIMEOUT', label: '超时' },
      { value: 'CASE:CANCEL', label: '取消确认' },
    ];
  if (node && effectiveNodeType(node) === 'ITERATE')
    return [
      { value: 'CASE:MET', label: '条件满足' },
      { value: 'CASE:EXHAUSTED', label: '达到上限' },
    ];
  if (node && isReleaseNode(node))
    return [
      { value: 'SUCCESS', label: '全部发布成功' },
      { value: 'PARTIAL_SUCCESS', label: '部分发布成功' },
    ];
  if (node?.type === 'CONDITION' && node.branch)
    return [
      ...node.branch.cases.map(({ id, label, value, op }, index) => ({
        value: `CASE:${id}` as const,
        label:
          label ||
          (op
            ? { EQ: '=', NE: '≠', GT: '>', GTE: '≥', LT: '<', LTE: '≤', QUALITY: '质量' }[op] +
              ' ' +
              value
            : value) ||
          `规则 ${index + 1}`,
      })),
      { value: 'DEFAULT', label: '默认' },
    ];
  if (node?.type === 'CONDITION')
    return [
      { value: 'TRUE', label: '成立' },
      { value: 'FALSE', label: '不成立' },
    ];
  if (node?.type === 'SWITCH')
    return [
      ...(node.switch?.cases ?? []).map((value, i) => ({
        value: `CASE:${i}` as const,
        label: value || `选项 ${i + 1}`,
      })),
      { value: 'DEFAULT', label: '默认' },
    ];
  return [];
}

export function branchLabel(when: GraphEdge['when'], node?: GraphNode) {
  return branchOptions(node).find((item) => item.value === when)?.label ?? when;
}
