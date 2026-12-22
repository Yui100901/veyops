export interface User {
  id: string;
  username: string;
  role: 'ADMIN' | 'OPERATOR' | 'VIEWER';
  restricted?: boolean;
  mustChangePassword: boolean;
  passwordChangeRecommended: boolean;
}
export const userRoleNames = {
  ADMIN: '管理员',
  OPERATOR: '操作员',
  VIEWER: '只读用户',
} satisfies Record<User['role'], string>;

export interface ManagedUser extends Omit<User, 'passwordChangeRecommended'> {
  status: 'ACTIVE' | 'DISABLED';
  createdAt: number;
  updatedAt: number;
}
export interface SystemRuntimeDefaults {
  defaultMaxParallelTargets: number;
  defaultOperationFailurePolicy: 'CONTINUE' | 'STOP';
  defaultOperationTimeoutSeconds: number;
  maxConcurrentFlowsPerServer: number;
  targetWorkspaceRoot: string;
}
export type ProjectExecutionOverrides = {
  [Key in 'defaultMaxParallelTargets' | 'targetWorkspaceRoot']?: SystemRuntimeDefaults[Key] | null;
};
export interface ProjectExecutionSettings {
  system: SystemRuntimeDefaults;
  overrides: ProjectExecutionOverrides;
  effective: SystemRuntimeDefaults;
}
export interface Credential {
  id: string;
  name: string;
  type: string;
  status: string;
  createdAt: number;
}
export interface Server {
  dockerSocketPath?: string;
  id: string;
  name: string;
  host: string;
  port: number;
  username: string;
  credentialId: string;
  hostKeyFingerprint: string;
  automaticExecutionEnabled?: boolean;
  tags: string[];
  status: string;
  lastCheckedAt: number | null;
  osType: string | null;
  description?: string;
}
export interface ServerGroup {
  revision?: number;
  memberRevision?: number;
  id: string;
  name: string;
  description?: string;
  serverIds: string[];
  projects?: ServerProjectReference[];
  deployedServices?: ServerDeployedService[];
  recentDeployments?: DeploymentSummary[];
}
export interface ServerDeployedService {
  projectId: string;
  projectName: string;
  serviceId: string;
  serviceName: string;
  serverId: string;
  serverName: string | null;
  scopeKey: string;
  method?: 'FILE' | 'COMPOSE';
  location?: string;
  current: ServerReleaseHead;
  latestAttempt: ServerReleaseHead;
}
export interface ServerReleaseHead {
  status: string;
  healthStatus: string | null;
  healthObservedAt: number | null;
  environmentName: string | null;
  releaseVersion?: string | null;
  deploymentRecordId: string | null;
  releaseTaskId: string;
  startedAt: number;
  finishedAt: number | null;
  errorSummary: string | null;
}
export interface ServerProjectReference extends Pick<Project, 'id' | 'name' | 'slug'> {
  references?: {
    sourceKind: string;
    sourceId: string;
    state: string;
    serviceId?: string;
    version?: number;
    flowId?: string;
    flowName?: string;
    nodeId?: string;
    nodeName?: string;
    fieldId?: string;
    runId?: string;
    taskId?: string;
    label?: string;
  }[];
}
export interface DeploymentSelection {
  targetId?: string | null;
  serverIds?: string[];
  groupIds?: string[];
  strategy?: 'PARALLEL' | 'SEQUENTIAL';
  maxParallel?: number;
  failurePolicy?: 'CONTINUE' | 'STOP';
}
export interface DeploymentSummary {
  id: string;
  taskId: string;
  serviceId: string;
  environmentId: string;
  serverId: string;
  status: string;
  healthStatus: string;
  releaseVersion: string;
  startedAt: number | null;
  finishedAt: number | null;
  projectId?: string;
}
export interface DeploymentRecord extends DeploymentSummary {
  artifactId?: string | null;
  deployPath?: string;
  previousDeploymentId?: string | null;
  rollbackAvailable?: boolean;
  rollbackUnavailableReason?: string;
  isCurrent?: boolean;
  rollbackOfDeploymentId?: string | null;
  rollbackStatus?: string | null;
  composeRelease?: ComposeReleaseEvidence;
}
export type ComposeTemplateReference =
  | { source: 'ARCHIVE'; path?: string; checksum: string }
  | {
      source: 'REPOSITORY_FILE';
      path: string;
      repositoryId: string;
      commitSha: string;
      checksum: string;
    }
  | { source: 'SERVICE_ENVIRONMENT'; path: string; version: number; checksum: string };
export type ComposeReleaseEvidence = {
  template: ComposeTemplateReference;
  imageReference: string;
  imageId: string;
  images?: { artifactId: string; imageReference: string; imageId: string }[];
  composeProject?: string;
  dockerEngineId?: string;
};
export interface ReleasePolicy {
  requireApproval: boolean;
  requireCodeReview?: boolean;
  rollbackMode: 'OFF' | 'PREVIOUS_HEALTHY' | 'PINNED';
  pinnedDeploymentId?: string | null;
  archivePushedImage?: boolean;
  healthCheck: {
    httpUrl?: string | null;
    compose?: boolean;
    attempts: number;
    intervalSeconds: number;
    timeoutSeconds: number;
  };
}
export interface ServerDetail extends Server {
  active?: boolean;
  updatedAt: number;
  groups: Pick<ServerGroup, 'id' | 'name'>[];
  projects: ServerProjectReference[];
  recentDeployments: DeploymentSummary[];
  deployedServices: ServerDeployedService[];
  recentCommands: {
    id: string;
    taskId: string;
    taskType: string;
    name: string;
    status: string;
    exitCode: number | null;
    startedAt: number | null;
    finishedAt: number | null;
  }[];
  probeHistory: {
    id: string;
    status: string;
    checkedAt: number;
    osType: string | null;
    metrics?: {
      loadAverage: string;
      memoryTotalKb: number;
      memoryAvailableKb: number;
      diskTotalKb: number;
      diskAvailableKb: number;
    };
  }[];
}
export type WorkspaceOptions = { flows: boolean; delivery: boolean };
export type ProjectWorkspaceState = WorkspaceOptions & {
  revision: number;
  installed: WorkspaceOptions;
  monitor: boolean;
};
export interface Project {
  workspace?: WorkspaceOptions;
  id: string;
  name: string;
  slug: string;
  description: string;
  tags: string[];
  status: string;
  createdAt: number;
  serviceCount: number;
  environmentCount: number;
  environmentSetCount?: number;
}
export interface Repository {
  sourceNotice?: string;
  id: string;
  name: string;
  cloneUrl: string;
  defaultBranch: string | null;
  branchSyncStatus: 'PENDING' | 'CURRENT' | 'STALE' | 'ERROR';
  branchCount: number;
  branchNames: string[] | null;
  tagCount: number | null;
  tagNames: string[] | null;
  provider?: string;
  credentialId?: string | null;
  description?: string;
}
export interface ServiceAddressBinding {
  serverId: string;
  protocol: 'http' | 'https';
  port: number;
  host?: string;
  externalPort?: number;
  path?: string;
}
export interface ServiceAddress {
  probe?: import('./pages/projects/address-probe-data').AddressProbeSummary | null;
  id: string;
  name: string;
  url: string;
  binding?: ServiceAddressBinding;
}
export interface ServiceLogCollection {
  enabled: boolean;
  mode: 'DOCKER' | 'SYSTEMD';
  serverIds: string[];
  locations?: import('./pages/service-monitor/monitor-types').LocationInput[];
}
export const serviceTypeNames: Record<string, string> = {
  WEB: 'Web',
  API: 'API',
  WORKER: 'Worker',
  SCHEDULED_JOB: '定时任务',
  STATIC_SITE: '静态站点',
  DOCKER_SERVICE: 'Docker 服务',
  CUSTOM: '自定义',
};
export interface Service {
  id: string;
  name: string;
  slug: string;
  serviceType: string;
  runtimeName: string;
  logCollection: ServiceLogCollection;
  description?: string;
  revision: number;
  addresses: ServiceAddress[];
}
export interface Environment {
  id: string;
  name: string;
  slug: string;
  environmentType: string;
  repositoryEnvFile?: string | null;
  defaultTargetSelection?: DeploymentSelection | null;
  description?: string;
}
export interface ProjectDetail extends Project {
  workspace?: ProjectWorkspaceState;
  archived?: boolean;
  repositories: Repository[];
  services: Service[];
  environments: Environment[];
  archivedServices?: Pick<Service, 'id' | 'name'>[];
  archivedEnvironments?: Pick<Environment, 'id' | 'name'>[];
  archivedRepositories?: string[];
  deploymentTargets?: ServerGroup[];
  recentDeployments?: DeploymentSummary[];
}
export type DeliveryStepType =
  'CHECKOUT' | 'ENVIRONMENT' | 'INSTALL' | 'BUILD' | 'TEST' | 'SHELL' | 'PACKAGE' | 'DEPLOY';
export interface DeliveryStepNode {
  id: string;
  name: string;
  type: DeliveryStepType;
}
export interface NodeTaskSource {
  flow?: {
    projectId: string;
    runId: string;
    nodeId: string;
    nodeRunId: string;
    entryId: string;
    version: number;
    iteration: number;
    deadlineAt: number;
    grantId: string;
    grantRevision: number;
    ruleId?: string;
  };
  kind: 'GROUP' | 'NODE' | 'DYNAMIC';
  dynamic?: { typeId: string; groupId?: string; tags?: string[] };
  id: string;
  name: string;
  revision: number;
  memberRevision?: number;
}
export interface NodeActionPolicy {
  strategy: 'SEQUENTIAL' | 'PARALLEL' | 'BATCHED';
  failurePolicy: 'CONTINUE' | 'STOP';
  maxParallel: number;
  receiptTimeoutSeconds?: number;
  canary?: boolean;
  batchSize?: number;
  successPercent?: number;
}
export interface NodeBatch {
  number: number;
  first: number;
  size: number;
  canary: boolean | 0 | 1;
  successPercent: number;
  status?: 'PENDING' | 'RUNNING' | 'PASSED' | 'STOPPED' | 'PAUSED' | 'CANCELLED';
  reason?: string;
  successful?: number;
  failed?: number;
  cancelled?: number;
  uncertain?: number;
  startedAt?: number;
  decidedAt?: number;
}
export interface NodeOutcome {
  protocol?: string;
  transportAckedAt?: number;
  progress?: number;
  operationId: string;
  nodeId: string;
  nodeName: string;
  typeId: string;
  typeVersion: number;
  status:
    'PENDING' | 'DISPATCHING' | 'ACCEPTED' | 'SUCCESS' | 'FAILED' | 'CANCELLED' | 'NEEDS_ATTENTION';
  queuedAt: number;
  sentAt: number | null;
  deadlineAt: number | null;
  finishedAt: number | null;
  errorSummary?: string;
  canRetry?: boolean;
  retryTaskId?: string;
  resolution?: string;
  resolvedBy?: string;
  resolvedAt?: number;
  result?: Record<string, ParameterValue>;
  receipts: {
    outcome: 'SUCCESS' | 'FAILED';
    receivedAt: number;
    disposition: 'APPLIED' | 'CONFLICT' | 'LATE';
  }[];
}
export interface Task {
  nodeAction?: {
    name: string;
    source: NodeTaskSource;
    capability: { id: string; version: number };
    policy: NodeActionPolicy;
  };
  nodeSource?: NodeTaskSource;
  nodeTargets?: NodeOutcome[];
  nodeBatches?: NodeBatch[];
  canCancel?: boolean;
  batchId?: string | null;
  imageOperation?: {
    operation:
      | 'PULL'
      | 'DELETE'
      | 'MIGRATE'
      | 'EXPORT'
      | 'IMPORT'
      | 'TAG'
      | 'UNTAG'
      | 'PUSH'
      | 'CREATE_CONTAINER';
    archive?: import('./pages/images/image-types').ImageArchive;
    reference: string;
    imageId?: string;
    sourceServerName?: string;
    sourceServerId?: string;
    destination?: 'DOWNLOAD' | 'SERVER_DIRECTORY';
    directory?: string;
    downloadUrl?: string;
  };
  interactive?: boolean;
  id: string;
  canReuseCommand?: boolean;
  sourceTaskId?: string;
  canDelete?: boolean;
  flowRunId?: string;
  flowNodeId?: string;
  createdBy?: string | null;
  projectId?: string | null;
  projectName?: string;
  serviceId?: string | null;
  environmentId?: string | null;
  type: string;
  executionMode?: 'BUILD_ONLY' | 'DEPLOY' | 'DEPLOY_ARTIFACT' | null;
  approvalStatus?: 'PENDING' | 'APPROVED' | null;
  deliveryStage?: 'BUILD' | 'DEPLOY' | null;
  sourceBuildTaskId?: string | null;
  deploymentTaskId?: string | null;
  deploymentSkippedReason?: string | null;
  deployAfterBuild?: boolean;
  pipelineRunId?: string | null;
  pipelineGraph?: { buildLocation: 'TARGET' | 'MANAGER'; nodes: DeliveryStepNode[] };
  result?: {
    aiAnalysis?:
      | { status: 'SUCCESS'; summary: string; failedPhase: string | null; nextActions: string[] }
      | { status: 'UNAVAILABLE' };
  } | null;
  name: string;
  status: string;
  createdAt: number;
  startedAt: number | null;
  finishedAt: number | null;
  errorSummary?: string;
  errorMessage?: string;
}
export interface TaskTarget {
  startedAt?: number | null;
  sshFailure?: 'CONNECTION' | 'AUTHENTICATION' | 'DISPATCHED' | null;
  id: string;
  serverId: string;
  serverName: string;
  host: string;
  status: string;
  exitCode: number | null;
  errorSummary?: string;
  canRetry?: boolean;
}
export type ParameterValue = string | number | boolean;
export interface OperationParameter {
  name: string;
  type: 'STRING' | 'NUMBER' | 'BOOLEAN';
  required?: boolean;
  defaultValue?: ParameterValue;
  description?: string;
}
export interface OperationStep {
  name: string;
  command: string;
  timeout?: number;
  failurePolicy?: 'STOP' | 'CONTINUE';
}
export interface Plan {
  id: string;
  name: string;
  description: string;
  category: string;
  osRequirements?: string;
  currentVersion: number;
  version?: number;
  steps: OperationStep[];
  parameters?: OperationParameter[];
  preChecks?: OperationStep[];
  postChecks?: OperationStep[];
  enabled?: boolean;
}
export interface Dashboard {
  servers: { total: number; online: number; offline: number; unknown: number };
  projects: number;
  services: { total: number; running: number; abnormal: number };
  totalTasks: number;
  activeTasks: number;
  recentTasks: Task[];
  recentFailedTasks: Task[];
  recentDeployments: DashboardDeployment[];
}
export interface DashboardDeployment extends Omit<
  DeploymentSummary,
  'serverId' | 'healthStatus' | 'releaseVersion'
> {
  projectId: string;
  projectName: string;
  serviceName: string;
  environmentName: string;
  serverId: string | null;
  serverName: string;
  healthStatus: string | null;
  releaseVersion: string | null;
  createdAt: number;
}
export interface Audit {
  id: string;
  userId?: string;
  username?: string;
  actorId?: string;
  action: string;
  resourceType?: string;
  resourceId?: string;
  createdAt: number;
  details?: unknown;
}
