import type { GraphIssueLocation } from '../../../api';
import type { DeploymentSelection } from '../../../models';
import { graphCanvasNodeModel, isReleaseNode, type GraphNode } from '../execution-graph-definition';
import type { GraphDocument, GraphField } from '../execution-graph-definition';
import {
  simplifiedArtifactParameterKey,
  simplifiedArtifactRuntimeInputs,
  simplifiedModel,
  simplifiedReleaseKinds,
  simplifiedTarget,
  platformEntry,
  simplifiedWorkspaceInput,
} from '../simplified-flow';
import type { SimplifiedSource, EntryParameter } from '../simplified-flow';
import { pathHighlight } from './execution-graph-draft-impact';

export const triggerChoices = {
  RUN: '定时构建',
  POLL: '仓库有更新时构建',
  WEBHOOK: 'Git 推送 Webhook',
  UPSTREAM: '上游执行流完成后运行',
  API: '认证 API',
} as const;

export const eventFields = {
  repository: '仓库',
  commit: '实际提交 SHA',
  ref: 'Git 引用',
  eventId: '事件 ID',
  scheduledAt: '计划触发时间',
  upstreamRunId: '上游运行 ID',
  upstreamStatus: '上游状态',
} as const;

export type TriggerChoice = keyof typeof triggerChoices;
export type EventField = keyof typeof eventFields;
export type ParameterMapping =
  | { source: 'EVENT'; field: EventField }
  | { source: 'VALUE'; value: unknown }
  | { source: 'UPSTREAM_OUTPUT'; fieldId: string };

export interface BuildGrant {
  credentialId: string;
  nodeId: string;
  step: 'install' | 'build' | 'script';
  key: string;
  delivery: 'VALUE' | 'FILE' | 'USERNAME' | 'PASSWORD' | 'SSH_KEY_FILE';
  purpose: string;
}
export type BuildConsumer = Pick<BuildGrant, 'nodeId' | 'step'> & { label: string };
function buildConsumers(nodes: GraphNode[]) {
  const result: BuildConsumer[] = [];
  for (const node of nodes) {
    const nodeId = node.id;
    if (node.type === 'BUILD' && node.build?.installCommand)
      result.push({ nodeId, step: 'install', label: node.name + ' · 安装依赖' });
    if (node.type === 'BUILD' && node.build?.buildCommand)
      result.push({ nodeId, step: 'build', label: node.name + ' · 构建' });
    if ((node.type === 'CHECK' || node.type === 'SHELL') && node.shell?.command)
      result.push({ nodeId, step: 'script', label: node.name + ' · 命令' });
  }
  return result;
}
export interface PushFilter {
  branches?: string[];
  excludeBranches?: string[];
  paths?: string[];
  excludePaths?: string[];
}

export interface TriggerConfig {
  pushFilter?: PushFilter;
  buildGrants?: BuildGrant[];
  name: string;
  kind: 'CRON' | 'WEBHOOK' | 'API' | 'UPSTREAM';
  flowId: string;
  enabled: boolean;
  version?: number | null;
  parameterMappings?: Record<string, ParameterMapping>;
  sourceId?: string | null;
  repositoryId?: string | null;
  ref?: string | null;
  refPrefix?: string | null;
  tagPattern?: string;
  cron?: string | null;
  timeZone?: string | null;
  cronMode?: 'RUN' | 'POLL';
  buildOnFirstObservation?: boolean;
  webhookProtocol?: 'GITEA' | 'BEARER' | 'SIGNED';
  credentialId?: string | null;
  inputValue?: string | null;
  upstreamFlowId?: string | null;
  upstreamStatus?: 'SUCCESS' | 'FAILED' | 'ANY' | null;
}

export interface TriggerRule extends TriggerConfig {
  requiresAuthorization?: boolean;
  id: string;
  nextAt: number | null;
  receivePath?: string;
  testReceivePath?: string;
  secret?: string;
  resolvedRepositoryId?: string;
  resolvedRef?: string;
  observation?: { commitSha?: string | null; lastCheckedAt?: number; error?: string | null } | null;
}

export function upstreamTriggerLinks(
  rules: readonly TriggerRule[] | undefined,
  endpoints: readonly { startId: string; endId: string }[],
) {
  const pairs = new Map(endpoints.map(({ startId, endId }) => [startId, endId]));
  return (rules ?? []).flatMap((rule) => {
    if (!rule.enabled || rule.kind !== 'UPSTREAM' || !rule.upstreamFlowId) return [];
    const from = pairs.get(rule.upstreamFlowId);
    return from && pairs.has(rule.flowId)
      ? [{ id: rule.id, name: rule.name, from, to: rule.flowId }]
      : [];
  });
}

export interface TriggerEvent {
  id: string;
  eventId: string;
  status: string;
  source?: string;
  runId?: string | null;
  runStatus?: string | null;
  runs?: { runId: string; serverId: string | null; serverName: string | null; status: string }[];
  error?: string | null;
  createdAt: number;
  finishedAt?: number | null;
  version?: number | null;
  ruleRevision?: string;
  repositoryId?: string | null;
  ref?: string | null;
  commitSha?: string | null;
  previousCommitSha?: string | null;
  scheduledAt?: number | null;
  upstreamRunId?: string | null;
  upstreamStatus?: string | null;
  metadata?: {
    receiptCode?: string;
    pushBase?: string;
    changedPathCount?: number;
    pathMatched?: boolean;
    eventSource?: string;
    repositoryId?: string;
    ref?: string;
    commitSha?: string;
    previousCommitSha?: string;
    scheduledAt?: number;
    checkedAt?: number;
    upstreamRunId?: string;
    upstreamStatus?: string;
  };
}

export interface TriggerPreflight {
  grantReview?: {
    version: number;
    ref: string;
    repositoryId: string;
    serverIds: string[];
    digest: string;
  };
  eligible: boolean;
  version: number | null;
  nextTimes: number[];
  timeZone?: string;
  issue?: TriggerPreflightIssue;
  checkout?: { repositoryId: string; ref: string; nodeId: string };
}

export interface TriggerPreflightIssue extends GraphIssueLocation {
  message: string;
  flowId?: string;
  nodeId?: string;
  fieldId?: string;
}

export interface TriggerFlow {
  allowedSources?: string[];
  parameters?: EntryParameter[];
  consumers?: BuildConsumer[];
  id: string;
  name: string;
  inputs: GraphField[];
  outputs: GraphField[];
  sources?: SimplifiedSource[];
  useUpstreamArtifact?: boolean;
  requiresHistoryDirectory?: boolean;
  fixedExecutionServerCount?: number;
  requiredArtifacts?: {
    field: GraphField;
    serviceId?: string;
    artifactDefinitionId?: string;
    targets?: DeploymentSelection;
    deliveryMethod?: 'FILE' | 'COMPOSE';
  }[];
}

function requiredArtifacts(
  start: GraphNode | undefined,
  path: GraphNode[],
  workspace?: GraphField,
): NonNullable<TriggerFlow['requiredArtifacts']> {
  const bindings = new Map(
    start?.start?.artifacts?.map((artifact) => [
      simplifiedArtifactParameterKey(artifact),
      artifact.artifactDefinitionId,
    ]),
  );
  const modern = simplifiedArtifactRuntimeInputs(start?.start).map((field) => ({
    field,
    artifactDefinitionId: bindings.get(field.id),
  }));
  if (workspace && !workspace.required && start?.start?.artifacts !== undefined)
    modern.push({ field: workspace, artifactDefinitionId: undefined });
  const release = start?.start?.release;
  if (release?.artifactSource !== 'RUN_PARAMETER') return modern;
  const deliveryMethod = path.find(isReleaseNode)?.deploy?.method;
  return [
    ...modern,
    {
      field: {
        id: 'artifactId',
        name: '触发时使用的产物版本',
        type: 'ARTIFACT' as const,
        required: true,
        acceptedArtifactTypes: simplifiedReleaseKinds(deliveryMethod),
      },
      serviceId: release.serviceId,
      artifactDefinitionId: release.artifactDefinitionId,
      targets: simplifiedTarget(start?.start),
      deliveryMethod,
    },
  ];
}

function usesUpstreamArtifact(start?: GraphNode) {
  return Boolean(
    start?.start?.release?.useUpstreamArtifact ||
    start?.start?.artifacts?.some(({ source }) => source === 'UPSTREAM'),
  );
}

export function triggerChoice(rule: TriggerConfig): TriggerChoice {
  return rule.kind === 'CRON' ? (rule.cronMode ?? 'RUN') : rule.kind;
}

export function triggerFlows(definition: GraphDocument['draft']): TriggerFlow[] {
  const { canvas } = definition;
  if (!canvas)
    return definition.flows.map(({ id, name, model, nodes, edges }) => {
      const start = nodes.find(({ type }) => type === 'START');
      const workspace = simplifiedWorkspaceInput({ id, name, model, nodes, edges });
      return {
        id,
        name,
        inputs: start?.inputs ?? [],
        outputs: nodes.find(({ type }) => type === 'END')?.outputs ?? [],
        ...(model === simplifiedModel && {
          consumers: buildConsumers(nodes),
          allowedSources: start?.start?.allowedSources,
          parameters: start?.start?.parameters,
          sources: start?.start?.sources ?? [],
          useUpstreamArtifact: usesUpstreamArtifact(start),
          fixedExecutionServerCount: platformEntry(nodes)
            ? undefined
            : (simplifiedTarget(start?.start)?.serverIds.length ?? 0),
          requiredArtifacts: requiredArtifacts(start, nodes, workspace),
          requiresHistoryDirectory: workspace?.required,
        }),
      };
    });
  const nodes = new Map(canvas.nodes.map((node) => [node.id, node]));
  const ends = new Map(canvas.endpoints.map(({ startId, endId }) => [startId, endId]));
  return canvas.nodes.flatMap((start) => {
    if (start.type !== 'START') return [];
    const endId = ends.get(start.id);
    const path = pathHighlight(canvas, start.id)?.nodes;
    const flowNodes = path ? canvas.nodes.filter(({ id }) => path.has(id)) : [];
    const model = graphCanvasNodeModel(canvas, start);
    const workspace = simplifiedWorkspaceInput({
      id: start.id,
      name: start.name,
      model,
      nodes: flowNodes,
      edges: canvas.edges,
    });
    return [
      {
        id: start.id,
        name: start.name,
        inputs: start.inputs ?? [],
        outputs: (endId ? nodes.get(endId)?.outputs : undefined) ?? [],
        ...(model === simplifiedModel && {
          consumers: buildConsumers(flowNodes),
          allowedSources: start.start?.allowedSources,
          parameters: start.start?.parameters,
          sources: start.start?.sources ?? [],
          useUpstreamArtifact: usesUpstreamArtifact(start),
          fixedExecutionServerCount: platformEntry(flowNodes)
            ? undefined
            : (simplifiedTarget(start.start)?.serverIds.length ?? 0),
          requiredArtifacts: requiredArtifacts(start, flowNodes, workspace),
          requiresHistoryDirectory: workspace?.required,
        }),
      },
    ];
  });
}

export function triggerDate(value: number, timeZone?: string) {
  try {
    return new Intl.DateTimeFormat('zh-CN', {
      dateStyle: 'short',
      timeStyle: 'short',
      timeZone: timeZone || undefined,
    }).format(value);
  } catch {
    return String(value);
  }
}

export function tagRuleLabel(pattern: string) {
  if (pattern === 'SEMVER') return '语义化版本标签';
  if (pattern === '*') return '全部 Git 标签';
  return 'Git 标签以 ' + pattern.slice(0, -1) + ' 开头';
}

export function triggerRequest(config: TriggerConfig, enabled: boolean, version?: number | null) {
  const choice = triggerChoice(config);
  const hasSource = choice === 'POLL' || choice === 'WEBHOOK' || choice === 'API';
  return {
    name: config.name.trim(),
    kind: config.kind,
    flowId: config.flowId,
    enabled,
    ...(version && { version }),
    ...(enabled && config.buildGrants?.length && { buildGrants: config.buildGrants }),
    parameterMappings: config.parameterMappings ?? {},
    ...(config.inputValue && { inputValue: config.inputValue }),
    ...(config.kind === 'CRON' && {
      cronMode: choice,
      cron: config.cron?.trim(),
      timeZone: config.timeZone?.trim() || undefined,
      ...(choice === 'POLL' && {
        buildOnFirstObservation: Boolean(config.buildOnFirstObservation),
      }),
    }),
    ...(hasSource && {
      ...(config.sourceId && choice !== 'API'
        ? { sourceId: config.sourceId }
        : {
            repositoryId: config.repositoryId || undefined,
            ref: config.ref?.trim() || undefined,
            refPrefix: config.refPrefix?.trim() || undefined,
          }),
    }),
    ...(config.kind === 'WEBHOOK' && {
      webhookProtocol: config.webhookProtocol ?? 'SIGNED',
      ...(config.pushFilter && { pushFilter: config.pushFilter }),
      ...(config.tagPattern !== undefined && { tagPattern: config.tagPattern }),
      credentialId:
        config.webhookProtocol === 'SIGNED' ? config.credentialId || undefined : undefined,
    }),
    ...(config.kind === 'UPSTREAM' && {
      upstreamFlowId: config.upstreamFlowId || undefined,
      upstreamStatus: config.upstreamStatus ?? 'SUCCESS',
    }),
  };
}

export function triggerSourceName(
  project: { repositories: { id: string; name: string }[] },
  id?: string | null,
) {
  return (
    id && (project.repositories.find(({ id: repositoryId }) => repositoryId === id)?.name ?? id)
  );
}
