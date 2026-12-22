import { OperationTargets } from '../OperationCallSettings';
import { ParameterReceipt } from '../EntryParameters';
import type { ProjectDetail } from '../../../models';
import { formatTime } from '../../../api';
import { graphNodeLabels } from '../execution-graph-definition';
import type {
  GraphEdge,
  GraphEnvironmentSetSummary,
  GraphFieldEvidence,
  GraphFieldSource,
  GraphNode,
} from '../execution-graph-definition';
import { deliveryPath } from '../../delivery/delivery-route';
import {
  artifactKindLabel,
  artifactVerificationLabels,
  type ArtifactPhysical,
  type ArtifactVerification,
} from '../../delivery/Delivery';
import { projectResourcePath } from '../../projects/project-workspace-route';
import { graphWorkbenchPath } from '../graph-workbench-context';
import { serverResourceHref } from '../../infrastructure/server-resource-route';
import {
  simplifiedArtifactSourceLabels,
  legacySimplifiedArtifactVariable,
  simplifiedArtifactParameterKey,
  workspaceRetentionLabels,
  type SimplifiedPublicPlan,
} from '../simplified-flow';
import './execution-graph-preview.css';

export function LFSReceipt({ info }: { info?: SimplifiedPublicPlan['sources'][number]['lfs'] }) {
  if (!info) return null;
  return (
    <small>
      Git LFS · {info.files} 个文件 · {info.bytes.toLocaleString('zh-CN')} 字节 ·{' '}
      {info.complete === undefined
        ? '检出时核验'
        : info.complete
          ? '完整性已确认'
          : '尚未确认完整性'}
    </small>
  );
}

interface NodeScope {
  flowId?: string;
  nodeId?: string;
  flowName?: string;
  nodeName?: string;
}

interface PlanTarget extends NodeScope {
  purpose: 'BUILD' | 'RELEASE';
  source: string;
  servers: { id: string; name: string; host?: string; port?: number }[];
  groupIds?: string[];
  strategy?: string;
  maxParallel?: number;
  failurePolicy?: string;
}

interface PlanSetting extends NodeScope {
  field: string;
  value: string | number | boolean | string[] | null;
  source: string;
}

interface PlanEnvironmentFile extends NodeScope {
  repositoryId?: string;
  commitSha?: string;
  branch?: string;
  tag?: string;
  path?: string;
  source: string;
  required?: boolean;
  status?: string;
  mappingKey?: string;
}

interface PlanVariable extends NodeScope {
  key: string;
  source: string;
  sensitive: boolean;
  overriddenSources?: string[];
  value?: string;
}

interface DeferredBinding extends NodeScope {
  field: string;
  producerNodeId?: string;
  producerField?: string;
}

interface WorkspaceCandidate {
  producerNodeId?: string;
  producerField?: string;
  repositoryId?: string;
  commitSha?: string;
  deferred: boolean;
}

interface ArtifactPreview {
  id: string;
  artifactId?: string;
  instanceId?: string;
  serverId?: string | null;
  physical?: ArtifactPhysical | null;
  verificationStatus?: ArtifactVerification;
  verificationReason?: string | null;
  temporary?: boolean;
  name?: string;
  type?: string;
  kind?: string;
  digest?: string;
  imageRepository?: string;
  imageReference?: string;
  composeTemplate?: { source: 'ARCHIVE'; path?: string; checksum: string };
  checksum?: string;
  commitSha?: string;
}

interface PreviewSource {
  id?: string;
  repositoryId?: string;
  branch?: string;
  tag?: string;
  ref?: string;
  path?: string;
  commitSha: string;
}

interface SourceReviewProof {
  repositoryId: string;
  commitSha: string;
  reviewId: string;
}

interface ArtifactChoice extends NodeScope {
  fieldId?: string;
  commitSha?: string;
  artifactIds?: string[];
  artifactRefs?: ArtifactPreview[];
  sourceSnapshot?: PreviewSource[];
  sourceReviews?: SourceReviewProof[] | null;
  sourceReviewPendingMaterialization?: boolean;
}

interface DeliveryPreview extends NodeScope {
  artifactFromNodeId?: string;
  artifactFromNodeName?: string;
  artifactFromField?: string;
  environmentId?: string;
  commitSha?: string;
  serverIds?: string[];
  artifactIds?: string[];
  artifactRefs?: ArtifactPreview[];
  requireApproval?: boolean;
  requireCodeReview?: boolean;
  sourceReviews?: SourceReviewProof[] | null;
  sourceReviewPendingMaterialization?: boolean;
  possibleArtifacts?: ArtifactChoice[];
  serviceId?: string;
  sourceSnapshot?: PreviewSource[];
  method?: 'FILE' | 'COMPOSE';
  artifactPath?: string;
  composeSource?: { kind: 'ARTIFACT' | 'REPOSITORY_FILE' };
  composeTemplate?:
    | { source: 'ARCHIVE'; checksum: string }
    | {
        source: 'REPOSITORY_FILE';
        repositoryId: string;
        commitSha: string;
        path: string;
        checksum: string;
      };
  rollbackBaseline?: Record<string, string>;
}

type ReleaseGateKind = 'SOURCE_REVIEW' | 'APPROVAL' | 'HEALTH_CHECK' | 'ROLLBACK_ARTIFACT';

export interface Preview extends DeliveryPreview {
  simplified?: SimplifiedPublicPlan;
  configurationHash: string;
  planSections?: Record<string, string>;
  version: number;
  flowId: string;
  environmentSet?: GraphEnvironmentSetSummary | null;
  parameters?: Record<string, unknown>;
  parameterSources?: Record<string, GraphFieldSource>;
  routing?: (GraphEdge & { status: 'CERTAIN' | 'POSSIBLE' | 'EXCLUDED' | 'OUTSIDE_FLOW' })[];
  nodes: {
    nodeId: string;
    name: string;
    type: GraphNode['type'];
    selected?: boolean;
    conditional?: boolean;
    inputs?: GraphFieldEvidence[];
    outputFields?: GraphFieldEvidence[];
    environment?: GraphFieldEvidence[];
  }[];
  deliveries?: DeliveryPreview[];
  gates?: {
    flowId: string;
    nodeId: string;
    name: string;
    kind: ReleaseGateKind;
    releaseNodeId?: string;
    buildNodeId?: string;
  }[];
  checkouts?: (NodeScope & {
    repositoryId: string;
    repositoryName?: string;
    ref?: string;
    versionSource?: string;
    triggerRepositoryId?: string;
    triggerCommitSha?: string;
    branch?: string;
    tag?: string;
    commitSha: string;
    fullClone?: boolean;
    fetchMode?: 'LATEST' | 'FULL';
    submodules?: SimplifiedPublicPlan['sources'][number]['submodules'];
    lfs?: SimplifiedPublicPlan['sources'][number]['lfs'];
    fetchModeDeferred?: boolean;
    directory?: string;
  })[];
  scripts?: (NodeScope & {
    serverId?: string;
    serverName?: string;
    environmentId?: string;
    serviceId?: string;
    directory?: string;
    workspace?: WorkspaceCandidate & {
      candidates?: WorkspaceCandidate[];
      optional?: boolean;
    };
    artifact?: {
      path: string;
      instances?: string[];
      producers?: { nodeId: string; fieldId: string }[];
    };
  })[];
  executionPlan?: {
    targets: PlanTarget[];
    settings: PlanSetting[];
    environmentFiles: PlanEnvironmentFile[];
    variables: PlanVariable[];
    deferred: DeferredBinding[];
  };
}

function checkoutModeLabel(checkout: NonNullable<Preview['checkouts']>[number]) {
  if (checkout.fetchModeDeferred) return '拉取方式由上游运行结果确定';
  return checkout.fetchMode === 'FULL' || checkout.fullClone ? '完整拉取' : '拉取最新';
}

const sourceNames: Record<string, string> = {
  RUN_INPUT: '运行参数',
  INPUT: '运行参数',
  TRIGGER_VALUE: '触发规则固定值',
  TRIGGER_EVENT: '触发事件',
  TRIGGER_COMMIT: '触发事件固定提交',
  TRIGGER_REF: '触发事件 Git 引用',
  UPSTREAM_OUTPUT: '上游最终输出',
  DEFAULT: '字段默认值',
  VALUE: '节点固定值',
  NODE_INPUT: '本节点输入',
  ENVIRONMENT_KEY: '入口变量集合',
  CREDENTIAL: '凭据引用',
  AS_GIT_REF: '转换为 Git 版本',
  REPOSITORY_DEFAULT: '仓库默认分支',
  NODE: '节点配置',
  START: '开始节点配置',
  SYSTEM: '系统默认',
  SYSTEM_DEFAULT: '系统默认',
  PROJECT: '项目配置',
  PROJECT_DEFAULT: '项目默认',
  SERVICE_ENVIRONMENT: '服务环境覆盖',
  PROJECT_ENVIRONMENT: '项目环境默认',
  ENVIRONMENT: '项目环境',
  ENVIRONMENT_SET: '入口变量集合',
  ENVIRONMENT_CONFIG: '项目环境',
  LEGACY_TARGET: '旧部署目标',
  MANAGER: '管理端',
  CONVENTION: '约定路径',
  REPOSITORY_FILE: '仓库环境文件',
  ENV_FILE: '仓库环境文件',
  FILE: '仓库环境文件',
  WORKSPACE: '上游工作区',
  OUTPUT: '上游输出',
  ARTIFACT: '构建产物',
  CONTEXT: '平台变量',
  PLATFORM: '平台变量',
};

const fieldNames: Record<string, string> = {
  artifact: '部署产物',
  buildLocation: '构建位置',
  buildMode: '构建方式',
  buildCommand: '构建命令',
  buildImage: '构建镜像',
  buildWorkspaceRoot: '构建工作区根目录',
  workspaceRoot: '工作区根目录',
  workingDirectory: '工作目录',
  artifactPath: '产物子路径',
  workDirectory: '工作目录',
  workspace: '工作区',
  directory: '工作目录',
  outputDir: '输出目录',
  installCommand: '依赖安装命令',
  deployMode: '发布方式',
  deployMethod: '发布方式',
  method: '发布方式',
  deployPath: '发布目录',
  composeFile: 'Compose 文件',
  composeFilePath: 'Compose 文件',
  composeSource: 'Compose 来源',
  composeVersion: 'Compose 模板版本',
  composeChecksum: 'Compose 模板 SHA-256',
  composeCommitSha: 'Compose 模板提交',
  dockerfilePath: 'Dockerfile 路径',
  startCommand: '启动命令',
  stopCommand: '停止命令',
  healthCheckCommand: '健康检查命令',
  rollbackStrategy: '回滚策略',
  rollbackMode: '回滚策略',
  rollbackOnFailure: '失败时回滚',
  requireApproval: '发布审批',
  requireCodeReview: '源码审核',
  logRetentionDays: '日志保留天数',
  taskLogRetentionDays: '日志保留天数',
  maxParallel: '最大并发',
  targets: '目标服务器',
  source: '源码',
  variables: '环境变量',
  environment: '环境',
  service: '服务',
};

const valueNames: Record<string, string> = {
  MANAGER: '管理端',
  TARGET: '目标端',
  FILE: '文件',
  COMPOSE: 'Docker Compose',
  DIRECTORY: '目录',
  DOCKER_IMAGE: 'Docker 镜像',
  PARALLEL: '并行',
  SEQUENTIAL: '顺序',
  CONTINUE: '失败后继续',
  STOP: '失败后停止',
};

const sectionNames: Record<string, string> = {
  targets: '目标成员与执行策略',
  buildTargets: '构建目标',
  releaseTargets: '发布目标',
  settings: '配置与策略',
  environmentFiles: '环境文件',
  variables: '变量与敏感引用',
  checkouts: '源码提交',
  artifacts: '部署产物',
  deliveries: '发布配置或产物',
  deferred: '运行时绑定',
  scripts: '脚本位置',
  parameters: '运行参数',
  inputs: '运行参数',
  path: '执行路径',
};

export const planSectionName = (field: string) => sectionNames[field] ?? field;

function settingValue(value: PlanSetting['value']) {
  if (typeof value === 'boolean') return value ? '开启' : '关闭';
  if (Array.isArray(value)) return value.join('、');
  if (typeof value === 'string') return valueNames[value] ?? (value || '—');
  return value == null ? '—' : String(value);
}

function names({ project, preview }: { project: ProjectDetail; preview: Preview }) {
  const named = (id: string | undefined, items: { id: string; name: string }[]) =>
    id ? (items.find((item) => item.id === id)?.name ?? id) : '—';
  return {
    node: ({ nodeId, nodeName, flowId, flowName }: NodeScope) => {
      const inRoot = !flowId || flowId === preview.flowId;
      const name =
        nodeName ?? (inRoot ? preview.nodes.find((node) => node.nodeId === nodeId)?.name : nodeId);
      return [inRoot ? undefined : (flowName ?? flowId), name ?? nodeId]
        .filter(Boolean)
        .join(' · ');
    },
    repository: (id?: string) => named(id, project.repositories),
    service: (id?: string) => named(id, project.services),
    environment: (id?: string) => named(id, project.environments),
  };
}

function WorkspaceSource({
  candidate,
  flowId,
  name,
}: {
  candidate: WorkspaceCandidate;
  flowId?: string;
  name: ReturnType<typeof names>;
}) {
  return (
    <>
      {candidate.producerNodeId && name.node({ flowId, nodeId: candidate.producerNodeId })}
      {candidate.producerField && <> / {candidate.producerField}</>}
      {candidate.repositoryId && ` · ${name.repository(candidate.repositoryId)}`}{' '}
      {candidate.commitSha && <code>{candidate.commitSha}</code>}
      {candidate.deferred && ' · 等待上游工作区'}
    </>
  );
}

export const sourceName = (source: string) => sourceNames[source] ?? source;

const fieldStates: Record<GraphFieldEvidence['state'], string> = {
  RESOLVED: '已解析',
  DEFERRED: '运行时解析',
  OMITTED: '已省略',
  DEFAULTED: '使用默认值',
  ERROR: '解析失败',
};
const policyNames = {
  ERROR: '缺值报错',
  OMIT: '缺值时省略',
  USE_DEFAULT: '缺值时采用默认值',
  REPOSITORY_DEFAULT: '缺值时采用仓库默认分支',
};

function displayEvidenceValue(
  field: GraphFieldEvidence,
  repositoryName?: (id: string) => string | undefined,
) {
  if (field.sensitive || field.type === 'CREDENTIAL' || field.source?.kind === 'CREDENTIAL')
    return '敏感引用';
  const value = field.value;
  if (field.type === 'REPOSITORY' && typeof value === 'string')
    return repositoryName?.(value) ?? value;
  if (field.type === 'GIT_FETCH_MODE' && (value === 'FULL' || value === 'LATEST'))
    return value === 'FULL' ? '完整拉取' : '拉取最新';
  if (typeof value === 'string') return value === '' ? '空字符串' : value;
  if (typeof value === 'number' || typeof value === 'boolean') return String(value);
  if (Array.isArray(value)) return value.length + ' 项';
  if (value && typeof value === 'object') {
    if (
      field.type === 'GIT_REF' &&
      'kind' in value &&
      'value' in value &&
      typeof value.value === 'string'
    )
      return String(value.kind) + ' · ' + value.value;
    if (field.type === 'SOURCE' && 'commitSha' in value && typeof value.commitSha === 'string')
      return value.commitSha;
    return '结构化值';
  }
  return undefined;
}

export function FieldEvidenceList({
  title,
  fields,
  expanded,
  linkSource,
  nameSource,
  repositoryName,
}: {
  title: string;
  fields?: GraphFieldEvidence[];
  expanded?: boolean;
  linkSource?: (source: GraphFieldSource) => string | undefined;
  nameSource?: (id: string) => string | undefined;
  repositoryName?: (id: string) => string | undefined;
}) {
  if (!fields?.length) return null;
  return (
    <details className="graph-field-card" open={expanded}>
      <summary>
        {title} · {fields.length} 项
      </summary>
      <dl className="graph-field-values">
        {fields.map((field) => {
          const source = field.source;
          const href = source && linkSource?.(source);
          const label =
            source &&
            [
              sourceName(source.kind),
              source.nodeId && (nameSource?.(source.nodeId) ?? source.nodeId),
              source.fieldId ?? source.key ?? source.eventField,
              source.transform && (source.transform === 'BRANCH' ? '转为分支' : '转为标签'),
            ]
              .filter(Boolean)
              .join(' · ');
          const value = displayEvidenceValue(field, repositoryName);
          return (
            <div key={field.fieldId}>
              <dt>
                {field.name} <small>{field.type}</small>
              </dt>
              <dd>
                {fieldStates[field.state]}
                {value !== undefined && (
                  <>
                    {' '}
                    · <code>{value}</code>
                  </>
                )}
                {label && (
                  <small>
                    {href ? (
                      <a className="text-link" href={href}>
                        {label}
                      </a>
                    ) : (
                      label
                    )}
                  </small>
                )}
                {field.onMissing && <small>{policyNames[field.onMissing]}</small>}
                {field.message && <small>{field.message}</small>}
              </dd>
            </div>
          );
        })}
      </dl>
    </details>
  );
}
const fieldName = (field: string) => fieldNames[field] ?? field;
const scopeKey = (scope: NodeScope) => `${scope.flowId ?? ''}:${scope.nodeId ?? ''}`;
const targetName = (purpose: PlanTarget['purpose']) =>
  purpose === 'BUILD' ? '构建目标' : '发布目标';

function address(host?: string, port?: number) {
  if (!host) return '';
  if (!port) return host;
  return `${host.includes(':') ? `[${host}]` : host}:${port}`;
}

function targetPolicy(target: PlanTarget) {
  if (target.source === 'MANAGER') return '';
  return [
    target.strategy && (valueNames[target.strategy] ?? target.strategy),
    target.maxParallel !== undefined && `最多 ${target.maxParallel} 台并发`,
    target.failurePolicy && (valueNames[target.failurePolicy] ?? target.failurePolicy),
  ]
    .filter(Boolean)
    .join(' · ');
}

function targetGroups(target: PlanTarget) {
  return target.groupIds?.length ? `分组 ${target.groupIds.join('、')}` : '';
}

function fileStatus(file: PlanEnvironmentFile) {
  if (['SKIPPED', 'MISSING', 'ABSENT'].includes(file.status ?? '')) return '未找到可选文件，已跳过';
  if (!file.commitSha) return '在运行中确定';
  return file.required ? '必需 · 已固定' : '可选 · 已固定';
}

function artifactRows(source: Pick<ArtifactChoice, 'artifactIds' | 'artifactRefs'>) {
  return source.artifactRefs?.length
    ? source.artifactRefs
    : (source.artifactIds ?? []).map((id): ArtifactPreview => ({ id }));
}

function artifactChoices(delivery: DeliveryPreview): ArtifactChoice[] {
  if (delivery.possibleArtifacts?.length) {
    return delivery.possibleArtifacts.map((choice) => ({
      flowId: delivery.flowId,
      flowName: delivery.flowName,
      ...choice,
    }));
  }
  if (!delivery.artifactFromNodeId && !artifactRows(delivery).length) return [];
  return [
    {
      ...delivery,
      nodeId: delivery.artifactFromNodeId,
      nodeName: delivery.artifactFromNodeName,
      fieldId: delivery.artifactFromField,
    },
  ];
}

function sourceReviewStatus(source: ArtifactChoice) {
  if (source.sourceReviewPendingMaterialization) return '本次产物登记后按实际仓库及提交复核';
  if (source.sourceReviews?.length) return '已核对产物来源，发布前再次复核';
  return '发布前按产物实际来源复核';
}

type PreviewNames = ReturnType<typeof names>;

const artifactTransferPolicy = {
  DIRECT_OR_MANAGER: '优先服务器直传，直传不可用时由平台中转',
  MANAGER: '由平台中转',
  SAME_SERVER: '同机使用',
};

function SourceDetails({ source, name }: { source: ArtifactChoice; name: PreviewNames }) {
  return (
    <>
      {source.commitSha && (
        <small>
          关联提交 · <code>{source.commitSha}</code>
        </small>
      )}
      {!!source.sourceSnapshot?.length && (
        <ul className="execution-plan-list" aria-label="仓库与提交">
          {source.sourceSnapshot.map((entry, index) => (
            <li key={`${entry.id ?? entry.repositoryId}:${index}`}>
              {name.repository(entry.repositoryId)}
              {entry.branch && ` · ${entry.branch}`}
              {entry.tag && ` · 标签 ${entry.tag}`} <code>{entry.commitSha}</code>
              {entry.ref && entry.ref !== entry.commitSha && ` · ${entry.ref}`}
              {entry.path && ` · ${entry.path}`}
            </li>
          ))}
        </ul>
      )}
    </>
  );
}

function DeliveryArtifacts({
  delivery,
  projectId,
  name,
}: {
  delivery: DeliveryPreview;
  projectId: string;
  name: PreviewNames;
}) {
  const choices = artifactChoices(delivery);
  if (!choices.length) return <SourceDetails source={delivery} name={name} />;
  return (
    <>
      {choices.length > 1 && <strong>可能使用的产物来源</strong>}
      {choices.map((source, index) => (
        <div className="execution-plan-artifact-source" key={index}>
          <strong>{source.nodeId ? '本次执行产出' : '已固定的历史产物'}</strong>
          {source.nodeId && (
            <span>
              {name.node(source)} / <code>{source.fieldId ?? '产物'}</code>
            </span>
          )}
          {artifactRows(source).map((artifact) => (
            <div key={artifact.id}>
              <a
                className="text-link"
                href={
                  '#' +
                  deliveryPath(projectId, 'artifacts', {
                    recordId: artifact.instanceId ?? artifact.artifactId ?? artifact.id,
                  })
                }
              >
                {artifact.name ?? artifact.id}
              </a>
              {(artifact.type || artifact.kind) &&
                ` · ${settingValue((artifact.type ?? artifact.kind)!)}`}
              {artifact.verificationStatus && (
                <span className="tag" title={artifact.verificationReason ?? undefined}>
                  {artifactVerificationLabels[artifact.verificationStatus]}
                </span>
              )}
              {artifact.temporary && <span className="tag">运行内临时产物</span>}
              {(artifact.serverId || artifact.physical?.serverId) && (
                <a
                  className="text-link"
                  href={serverResourceHref({
                    serverId: artifact.serverId ?? artifact.physical?.serverId,
                    projectId,
                    returnPath: window.location.hash.slice(1),
                  })}
                >
                  实物服务器
                </a>
              )}
              {(artifact.physical?.sha256 ||
                artifact.physical?.imageId ||
                artifact.digest ||
                artifact.checksum) && (
                <small>
                  <code>
                    {artifact.imageReference ??
                      (artifact.imageRepository ? artifact.imageRepository + ' · ' : '') +
                        (artifact.physical?.sha256 ??
                          artifact.physical?.imageId ??
                          artifact.digest ??
                          artifact.checksum)}
                  </code>
                </small>
              )}
              {artifact.composeTemplate && (
                <small>
                  Compose 归档 {artifact.composeTemplate.path} ·{' '}
                  <code>{artifact.composeTemplate.checksum}</code>
                </small>
              )}
            </div>
          ))}
          <SourceDetails source={source} name={name} />
          {(delivery.requireCodeReview || !!source.sourceReviews?.length) && (
            <div className="execution-plan-policy">
              <strong>源码审核</strong>
              {delivery.requireCodeReview && <span>{sourceReviewStatus(source)}</span>}
              {!!source.sourceReviews?.length && (
                <ul className="execution-plan-list">
                  {source.sourceReviews.map((review) => (
                    <li key={review.reviewId}>
                      {name.repository(review.repositoryId)} · <code>{review.commitSha}</code> ·
                      审核通过
                    </li>
                  ))}
                </ul>
              )}
            </div>
          )}
        </div>
      ))}
      {delivery.requireApproval && (
        <div className="execution-plan-policy execution-plan-approval">
          <strong>发布审批</strong>
          <span>执行到发布步骤时等待管理员审批</span>
        </div>
      )}
    </>
  );
}

const releaseStepNotes: Record<ReleaseGateKind, string> = {
  SOURCE_REVIEW: '管理员核对实际仓库与固定提交后继续。',
  APPROVAL: '执行到此节点时等待管理员确认。',
  HEALTH_CHECK: '在发布结果关联的目标上执行健康检查并记录状态。',
  ROLLBACK_ARTIFACT: '使用选定的历史产物执行回滚，并保留各目标结果。',
};

function isReleaseGate(type: GraphNode['type']): type is ReleaseGateKind {
  return Object.hasOwn(releaseStepNotes, type);
}

function previewGates(preview: Preview): NonNullable<Preview['gates']> {
  return (
    preview.gates ??
    preview.nodes.flatMap((node) =>
      node.selected !== false && isReleaseGate(node.type)
        ? [{ flowId: preview.flowId, nodeId: node.nodeId, name: node.name, kind: node.type }]
        : [],
    )
  );
}

export function SimplifiedPlanDetails({
  plan,
  project,
  origin,
  originQuery,
  showSources = false,
}: {
  plan: SimplifiedPublicPlan;
  project: ProjectDetail;
  origin?: string;
  originQuery?: string;
  showSources?: boolean;
}) {
  const release = plan.release;
  const transfer = release?.artifactTransfer;
  const finish = plan.finish;
  const workspaceRetention = finish.workspaceRetention ?? plan.workspaceRetention;
  const source = plan.workspaceSource;
  const historical = source?.kind === 'HISTORICAL' ? source : undefined;
  const hasWorkspace = Boolean(source || plan.workspacePath || plan.sources?.length);
  return (
    <>
      {plan.scene && (
        <section className="graph-field-card">
          <strong>场景实例 · {plan.scene.name}</strong>
          <p>
            {plan.scene.id} · 绑定修订 {plan.scene.revision}
            {plan.scene.environmentName && ' · 发布环境 ' + plan.scene.environmentName}
          </p>
        </section>
      )}
      <OperationTargets plan={plan} />
      {Object.entries(plan.resources ?? {}).map(
        ([id, pin]) =>
          pin.summary && (
            <section key={id} className="graph-field-card">
              <strong>
                {pin.summary.source.name} · {pin.summary.capability.name} v
                {pin.summary.capability.version}
              </strong>
              <p>
                本次执行 {pin.summary.count} 个节点 · 并发上限 {pin.summary.policy.maxParallel}
                {pin.summary.batches?.length
                  ? ' · ' +
                    pin.summary.batches.length +
                    ' 批 · 达标率 ' +
                    pin.summary.policy.successPercent +
                    '%'
                  : ''}
                {pin.summary.policy.canary ? ' · 首台验证' : ''}
              </p>
              <details>
                <summary>核对冻结的目标清单</summary>
                <ol>
                  {pin.summary.members.map((m) => (
                    <li key={m.id}>
                      {m.name} · {m.id}
                    </li>
                  ))}
                </ol>
              </details>
            </section>
          ),
      )}
      {plan.location === 'PLATFORM' && <p className="field-note">执行位置 · 平台</p>}
      {!!plan.pendingInputs?.length && (
        <section>
          <h4>运行时求值</h4>
          <p className="field-note">以下步骤在上游完成后读取数据。待定出口在运行时选择。</p>
          {plan.pendingInputs.map((n) => (
            <div key={n.id} className="execution-plan-row">
              <strong>{n.name}</strong>
              <span>
                {n.reads
                  ?.map((r) => r.as + ' ← ' + (r.nodeId ?? r.from) + '.' + r.key + ' · ' + r.type)
                  .join('、')}
              </span>
            </div>
          ))}
        </section>
      )}
      <ParameterReceipt inputs={plan.runtimeInputs} />
      {!!plan.dependencyCaches?.length && (
        <section>
          <h4>依赖缓存</h4>
          {plan.dependencyCaches.map((c) => (
            <div className="graph-field-card" key={c.nodeId}>
              <strong>
                {c.name} · {c.tool} ·{' '}
                {c.mode === 'SKIP'
                  ? '本次跳过'
                  : c.mode === 'REBUILD'
                    ? '本次重建'
                    : '按锁文件恢复'}
              </strong>
              <p>
                构建目录 / {c.lockFile} · {c.toolchain}
              </p>
              <p>
                <code>{c.path}…</code> · 已用 {(c.usedBytes / 1048576).toFixed(2)} / {c.maxMiB} MiB
                · {c.expireDays} 天过期
              </p>
            </div>
          ))}
          <small>
            容量按本项目、目标、入口和节点统计。实际命中取决于执行机、信任范围和检出的锁文件。
          </small>
        </section>
      )}
      {Boolean(plan.environmentEntries?.length) && (
        <section>
          <h4>环境变量加载顺序</h4>
          <ol className="execution-plan-list execution-plan-row execution-environment-entries">
            {plan.environmentEntries?.map((entry, index) => (
              <li key={index}>
                {entry.kind === 'SET' ? (
                  <>
                    变量集合 ·{' '}
                    <a
                      className="text-link"
                      href={
                        '#' +
                        projectResourcePath(project.id, {
                          resource: 'environment-sets',
                          environmentSetId: entry.id,
                          origin,
                          originQuery,
                        })
                      }
                    >
                      {entry.name} · 修订 {entry.revision}
                    </a>
                  </>
                ) : entry.kind === 'FILE' ? (
                  <>
                    文件 ·{' '}
                    {project.repositories.find(({ id }) => id === entry.repositoryId)?.name ??
                      entry.repositoryId}{' '}
                    · <code>{entry.path}</code> · <code>{entry.commitSha}</code>
                  </>
                ) : (
                  <>
                    单个变量 · <code>{entry.key}</code>
                    {entry.isSecret && ' · 敏感'}
                  </>
                )}
              </li>
            ))}
          </ol>
        </section>
      )}
      {Boolean(plan.artifactInputs?.length) && (
        <section>
          <h4>引用产物</h4>
          <ul className="execution-plan-list execution-plan-row">
            {plan.artifactInputs?.map((input) => {
              const { key, name, kind, source, artifactId, artifactDefinitionId } = input;
              const variable =
                input.environmentVariable ??
                input.legacyEnvironmentVariable ??
                (key ? legacySimplifiedArtifactVariable(key) : undefined);
              return (
                <li key={input.parameterId ?? simplifiedArtifactParameterKey(input)}>
                  {variable && (
                    <>
                      <code>{'$' + variable}</code>
                      {' · '}
                    </>
                  )}
                  <a
                    className="text-link"
                    href={
                      '#' +
                      deliveryPath(project.id, 'artifacts', {
                        ...(artifactId ? { recordId: artifactId } : { artifactDefinitionId }),
                        origin,
                        originQuery,
                      })
                    }
                  >
                    {name}
                  </a>
                  {' · ' +
                    artifactKindLabel(kind) +
                    ' · ' +
                    (input.usedDefault ? '入口默认版本' : simplifiedArtifactSourceLabels[source])}
                  {artifactId && (
                    <>
                      {' '}
                      · <code>{artifactId}</code>
                    </>
                  )}
                  {input.sourceRunId && (
                    <>
                      {' · '}
                      <a
                        className="text-link"
                        href={'#' + graphWorkbenchPath(project.id, { run: input.sourceRunId })}
                      >
                        来源运行 {input.sourceRunId.slice(0, 8)}
                      </a>
                      {input.sourceCommit && ' · ' + input.sourceCommit.slice(0, 12)}
                    </>
                  )}
                </li>
              );
            })}
          </ul>
        </section>
      )}
      {hasWorkspace && (
        <section>
          <h4>执行工作区</h4>
          <div className="execution-plan-row">
            <span>
              {plan.location === 'MANAGER'
                ? '管理端'
                : '目标端 · ' + (plan.serverName ?? plan.serverId ?? '—')}
            </span>
            {plan.workspacePath ? (
              <code>{plan.workspacePath}</code>
            ) : (
              source && <small>启动后分配本次独立执行目录</small>
            )}
            {plan.workspaceState && (
              <span className="tag">
                {
                  {
                    PENDING_CLEANUP: '待清理',
                    CLEANED: '已清理',
                    RETAINED: '已保留',
                  }[plan.workspaceState]
                }
              </span>
            )}
            {historical && (
              <>
                <div>
                  从运行{' '}
                  <a
                    className="text-link"
                    href={
                      '#' +
                      graphWorkbenchPath(project.id, {
                        pane: 'history',
                        run: historical.runId,
                        origin,
                        originQuery,
                      })
                    }
                  >
                    {historical.runId.slice(0, 8)}
                  </a>{' '}
                  的工作区快照构建
                </div>
                <small>
                  <a
                    className="text-link"
                    href={
                      '#' +
                      deliveryPath(project.id, 'artifacts', {
                        recordId: historical.artifactId,
                        origin,
                        originQuery,
                      })
                    }
                  >
                    来源目录产物
                  </a>
                  {' · '}
                  {formatTime(historical.createdAt)}
                  {historical.sizeBytes != null &&
                    ` · ${(historical.sizeBytes / 1024).toFixed(1)} KiB`}
                </small>
                {historical.sources.map(({ repositoryId, commitSha, checkoutPath }, index) => (
                  <small key={`${repositoryId}:${index}`}>
                    {project.repositories.find(({ id }) => id === repositoryId)?.name ??
                      repositoryId}
                    {' · '}
                    <code>{commitSha}</code>
                    {checkoutPath && (
                      <>
                        {' '}
                        · <code>{checkoutPath}</code>
                      </>
                    )}
                  </small>
                ))}
              </>
            )}
          </div>
        </section>
      )}
      {showSources && !historical && Boolean(plan.sources?.length) && (
        <section>
          <h4>实际源码与提交</h4>
          {plan.sources.map((source) => (
            <div key={source.id} className="execution-plan-row">
              <strong>
                {source.repositoryName ??
                  project.repositories.find(({ id }) => id === source.repositoryId)?.name ??
                  source.repositoryId}
              </strong>
              <code>{source.commitSha}</code>
              <LFSReceipt info={source.lfs} />
              {source.submodules?.map((m) => (
                <small key={m.path}>
                  子模块 {m.path} · <code>{m.commitSha}</code>
                </small>
              ))}
              <small>
                工作区相对路径 · <code>{source.path}</code>
              </small>
            </div>
          ))}
        </section>
      )}
      {release && (
        <section>
          <h4>{release.method === 'COMPOSE' ? 'Docker Compose 发布' : '受管文件发布'}</h4>
          <div className="execution-plan-row">
            <strong>
              {project.services.find(({ id }) => id === release.serviceId)?.name ??
                release.serviceId}
            </strong>
            {release.artifactId && (
              <small>
                产物实例 ·{' '}
                <a
                  className="text-link"
                  href={
                    '#' +
                    deliveryPath(project.id, 'artifacts', {
                      recordId: release.artifactId,
                      origin,
                      originQuery,
                    })
                  }
                >
                  <code>{release.artifactId}</code>
                </a>
              </small>
            )}
            {transfer && (
              <small>
                产物分发 ·{' '}
                {transfer.sourceServerId ? (
                  <a
                    className="text-link"
                    href={serverResourceHref({ serverId: transfer.sourceServerId })}
                  >
                    {transfer.sourceServerName ?? transfer.sourceServerId}
                  </a>
                ) : (
                  '管理端归档'
                )}
                {transfer.mode !== 'SAME_SERVER' && (plan.serverName || plan.serverId)
                  ? ` → ${plan.serverName ?? plan.serverId}`
                  : ''}
                {' · '}
                {artifactTransferPolicy[transfer.mode]}
              </small>
            )}
            {(release.images ?? (release.image ? [release.image] : [])).map((image) => (
              <small key={image.id}>
                本次发布镜像 · <code>{image.name}</code>
              </small>
            ))}
            {release.method === 'FILE' && release.contentPath && (
              <small>
                快照发布内容 · <code>{release.contentPath}</code>
              </small>
            )}
            {release.compose?.path && (
              <small>
                Compose 配置 · <code>{release.compose.path}</code>
              </small>
            )}
          </div>
        </section>
      )}
      <section>
        <h4>结束结果</h4>
        <div className="execution-plan-row">
          {workspaceRetention === 'PERSISTENT' && <span>执行目录作为产物保留</span>}
          {workspaceRetention === 'RUN' && <span>执行目录仅供本次运行使用</span>}
          {workspaceRetention === 'OFF' && <span>执行目录随运行结束清理</span>}
          {(workspaceRetention === 'ALWAYS_CLEAN' ||
            workspaceRetention === 'KEEP_ON_FAILURE' ||
            workspaceRetention === 'ALWAYS_KEEP') && (
            <span>工作区保留 · {workspaceRetentionLabels[workspaceRetention]}</span>
          )}
          {plan.pathArtifacts?.map(({ id, name, kind, relativePath }) => (
            <span key={id}>
              登记{artifactKindLabel(kind)}{' '}
              <a
                className="text-link"
                href={
                  '#' +
                  deliveryPath(project.id, 'artifacts', {
                    artifactDefinitionId: id,
                    origin,
                    originQuery,
                  })
                }
              >
                {name}
              </a>{' '}
              · <code>{relativePath}</code>
            </span>
          ))}
          {plan.imageTagVariable && (
            <span>
              脚本镜像标签变量 <code>{plan.imageTagVariable}</code>
            </span>
          )}
          {plan.imageTag && (
            <span>
              本次镜像 Tag <code>{plan.imageTag}</code>
            </span>
          )}
          {finish.images?.map(({ id, name, reference, push }) => (
            <span key={id}>
              登记镜像 <code>{reference ?? name}</code>
              {push && (
                <>
                  {' · 推送至 '}
                  <code>
                    {push.registryUrl}
                    {' / '}
                    {push.repository ?? name}
                  </code>
                </>
              )}
            </span>
          ))}
          {finish.requireRelease && (
            <span>
              {finish.requireRelease === 'HEALTHY'
                ? '检查所有目标均已激活且健康'
                : '检查所有目标均已激活'}
            </span>
          )}
          {!workspaceRetention &&
            !plan.pathArtifacts?.length &&
            !finish.images?.length &&
            !finish.requireRelease &&
            !plan.artifacts?.length && <span>汇总动作状态</span>}
        </div>
      </section>
      {Boolean(plan.artifacts?.length) && (
        <section>
          <h4>本次交付产物</h4>
          {plan.artifacts?.map((artifact) => (
            <div key={artifact.id} className="execution-plan-row">
              <a
                className="text-link"
                href={
                  '#' +
                  deliveryPath(project.id, 'artifacts', {
                    recordId: artifact.id,
                    origin,
                    originQuery,
                  })
                }
              >
                {artifact.displayName ?? artifact.name} · {artifactKindLabel(artifact.kind)}
              </a>
              {artifact.temporary && <span className="tag">运行内临时产物</span>}
              {artifact.lifecycleState === 'CLEANING' && <span className="tag">清理中</span>}
              {artifact.lifecycleState === 'DELETED' && <span className="tag">已清理</span>}
              {artifact.id === release?.artifactId && <span className="tag">本次发布使用</span>}
              {artifact.imageReference && <code>{artifact.imageReference}</code>}
              {artifact.digest && <code>{artifact.digest}</code>}
              {artifact.checksum && (
                <small>
                  校验和 · <code>{artifact.checksum}</code>
                </small>
              )}
              {artifact.commitSha && (
                <small>
                  源码提交 · <code>{artifact.commitSha}</code>
                </small>
              )}
            </div>
          ))}
        </section>
      )}
    </>
  );
}

export function ExecutionPlan({
  preview,
  project,
  returnPath,
  origin,
  originQuery,
}: {
  preview: Preview;
  project: ProjectDetail;
  returnPath?: string;
  origin?: string;
  originQuery?: string;
}) {
  const plan = preview.executionPlan;
  const name = names({ project, preview });
  const deliveries = preview.deliveries ?? (preview.serviceId ? [preview] : []);
  const releaseSteps = previewGates(preview);
  return (
    <div className="execution-plan">
      {preview.simplified && (
        <SimplifiedPlanDetails
          plan={preview.simplified}
          project={project}
          origin={origin}
          originQuery={originQuery}
          showSources={!preview.checkouts?.length}
        />
      )}
      {!preview.simplified?.environmentEntries?.length &&
        (!preview.simplified?.release ||
          preview.simplified.workspaceSource ||
          preview.simplified.sources?.length ||
          preview.environmentSet) && (
          <section>
            <h4>入口变量集合</h4>
            {preview.environmentSet ? (
              <a
                className="text-link"
                href={
                  '#' +
                  projectResourcePath(project.id, {
                    resource: 'environment-sets',
                    environmentSetId: preview.environmentSet.id,
                    origin,
                    originQuery,
                  })
                }
              >
                {preview.environmentSet.name} · 修订 {preview.environmentSet.revision}
              </a>
            ) : (
              <span>使用项目公共变量</span>
            )}
          </section>
        )}
      {!!releaseSteps.length && (
        <section>
          <h4>审核与发布步骤</h4>
          {releaseSteps.map((gate) => (
            <div className="execution-plan-row" key={`${gate.flowId}:${gate.nodeId}`}>
              <a
                className="text-link"
                href={
                  '#' +
                  graphWorkbenchPath(project.id, {
                    origin,
                    originQuery,
                    pane: 'published',
                    version: preview.version,
                    flow: gate.flowId,
                    node: gate.nodeId,
                  })
                }
              >
                {gate.name} · {graphNodeLabels[gate.kind]}
              </a>
              <span>{releaseStepNotes[gate.kind]}</span>
              {gate.releaseNodeId && (
                <small>
                  审批范围 · {name.node({ flowId: gate.flowId, nodeId: gate.releaseNodeId })}
                </small>
              )}
              {gate.buildNodeId && (
                <small>
                  审核整个构建的源码 ·{' '}
                  {name.node({ flowId: gate.flowId, nodeId: gate.buildNodeId })}
                </small>
              )}
            </div>
          ))}
        </section>
      )}
      {!!preview.checkouts?.length && (
        <section>
          <h4>源码与检出版本</h4>
          {preview.checkouts.map((checkout, index) => (
            <div className="execution-plan-row" key={`${scopeKey(checkout)}:${index}`}>
              <strong>{name.node(checkout)}</strong>
              <span>
                {checkout.repositoryName ?? name.repository(checkout.repositoryId)} ·{' '}
                {checkout.branch ?? (checkout.tag ? `标签 ${checkout.tag}` : '指定提交')} ·{' '}
                {checkoutModeLabel(checkout)}
              </span>
              <code>{checkout.commitSha}</code>
              <LFSReceipt info={checkout.lfs} />
              {checkout.submodules?.map((m) => (
                <small key={m.path}>
                  子模块 {m.path} · {name.repository(m.repositoryId)} · <code>{m.commitSha}</code>
                </small>
              ))}
              {checkout.directory && (
                <small>
                  工作区相对路径 · <code>{checkout.directory}</code>
                </small>
              )}
              {(checkout.ref || checkout.versionSource) && (
                <small>
                  {[checkout.ref, checkout.versionSource && sourceName(checkout.versionSource)]
                    .filter(Boolean)
                    .join(' · ')}
                </small>
              )}
              {checkout.triggerCommitSha && (
                <small>
                  触发事件提交 ·{' '}
                  {checkout.triggerRepositoryId && name.repository(checkout.triggerRepositoryId)}{' '}
                  <code>{checkout.triggerCommitSha}</code>
                </small>
              )}
            </div>
          ))}
        </section>
      )}
      {preview.parameterSources && Object.keys(preview.parameterSources).length > 0 && (
        <details className="graph-field-card">
          <summary>开始参数来源</summary>
          <dl className="graph-field-values">
            {Object.entries(preview.parameterSources).map(([id, source]) => (
              <div key={id}>
                <dt>{id}</dt>
                <dd>
                  {sourceName(source.kind)} {source.eventField}
                </dd>
              </div>
            ))}
          </dl>
        </details>
      )}
      {!preview.simplified &&
        preview.nodes
          .filter(
            (node) =>
              node.selected !== false &&
              (node.inputs?.length || node.environment?.length || node.outputFields?.length),
          )
          .map((node) => (
            <section key={node.nodeId}>
              <h4>{node.name}</h4>
              <FieldEvidenceList
                title="节点输入"
                fields={node.inputs}
                nameSource={(id) => preview.nodes.find(({ nodeId }) => id === nodeId)?.name}
              />
              <FieldEvidenceList
                title="节点环境绑定"
                fields={node.environment}
                nameSource={(id) => preview.nodes.find(({ nodeId }) => id === nodeId)?.name}
              />
              <FieldEvidenceList
                title="最终输出"
                fields={node.outputFields}
                nameSource={(id) => preview.nodes.find(({ nodeId }) => id === nodeId)?.name}
              />
            </section>
          ))}
      {plan &&
        plan.targets.length > 0 &&
        (['BUILD', 'RELEASE'] as const).map((purpose) => (
          <section key={purpose}>
            <h4>{targetName(purpose)}</h4>
            {plan.targets
              .filter((target) => target.purpose === purpose)
              .map((target, index) => (
                <div key={`${scopeKey(target)}:${index}`} className="execution-plan-row">
                  <div className="execution-plan-heading">
                    <strong>{name.node(target)}</strong>
                    <span className="tag">{sourceName(target.source)}</span>
                  </div>
                  {target.servers.length ? (
                    <ul className="execution-plan-list">
                      {target.servers.map((server) => (
                        <li key={server.id}>
                          <a
                            className="text-link"
                            href={serverResourceHref({
                              serverId: server.id,
                              projectId: project.id,
                              returnPath,
                            })}
                          >
                            {server.name}
                          </a>{' '}
                          {server.host && <code>{address(server.host, server.port)}</code>}
                        </li>
                      ))}
                    </ul>
                  ) : target.source === 'MANAGER' ? (
                    <span>管理端工作区</span>
                  ) : (
                    <span>运行时解析目标</span>
                  )}
                  {!!target.groupIds?.length && (
                    <ul className="execution-plan-list">
                      {target.groupIds.map((groupId) => (
                        <li key={groupId}>
                          <a
                            className="text-link"
                            href={serverResourceHref({
                              groupId,
                              projectId: project.id,
                              returnPath,
                            })}
                          >
                            查看目标分组
                          </a>
                        </li>
                      ))}
                    </ul>
                  )}
                  {targetPolicy(target) && <small>{targetPolicy(target)}</small>}
                </div>
              ))}
            {!plan.targets.some((target) => target.purpose === purpose) && (
              <p className="field-note">
                {purpose === 'BUILD' ? '本次路径不解析构建目标。' : '本次路径不解析发布目标。'}
              </p>
            )}
          </section>
        ))}
      {!!plan?.environmentFiles.length && (
        <section>
          <h4>仓库环境文件</h4>
          {plan.environmentFiles.map((file, index) => (
            <div className="execution-plan-row" key={`${scopeKey(file)}:${index}`}>
              <div className="execution-plan-heading">
                <strong>{name.node(file)}</strong>
                <span className="tag">{sourceName(file.source)}</span>
              </div>
              {file.path && <code>{file.path}</code>}
              {file.mappingKey && (
                <small>
                  映射键 · <code>{file.mappingKey}</code>
                </small>
              )}
              <span>{fileStatus(file)}</span>
              {file.repositoryId && (
                <small>
                  {name.repository(file.repositoryId)}
                  {file.branch && ` · ${file.branch}`}
                  {file.tag && ` · 标签 ${file.tag}`}{' '}
                  {file.commitSha && <code>{file.commitSha}</code>}
                </small>
              )}
            </div>
          ))}
        </section>
      )}
      {!!preview.scripts?.length && (
        <section>
          <h4>脚本位置</h4>
          {preview.scripts.map((script, index) => (
            <div className="execution-plan-row" key={`${scopeKey(script)}:${index}`}>
              <strong>{name.node(script)}</strong>
              <span>{script.serverName ?? script.serverId ?? '管理端工作区'}</span>
              {script.directory && (
                <small>
                  工作目录 · <code>{script.directory}</code>
                </small>
              )}
              {script.artifact && (
                <small>
                  读取产物 · <code>{script.artifact.path}</code>
                  {script.artifact.instances?.map((id) => (
                    <span key={id}>
                      {' '}
                      · <code>{id}</code>
                    </span>
                  ))}
                  {script.artifact.producers?.map(({ nodeId, fieldId }) => (
                    <span key={nodeId + ':' + fieldId}>
                      {' '}
                      · {name.node({ flowId: script.flowId, nodeId })} / {fieldId}
                    </span>
                  ))}
                </small>
              )}
              {script.workspace && (script.workspace.candidates || script.workspace.optional) ? (
                <div className="execution-plan-workspaces">
                  <small>工作区候选 · 按顺序使用实际可用的工作区</small>
                  <ol>
                    {(script.workspace.candidates ?? [script.workspace]).map((candidate, index) => (
                      <li key={index}>
                        <WorkspaceSource candidate={candidate} flowId={script.flowId} name={name} />
                      </li>
                    ))}
                    {script.workspace.optional && <li>无候选可用时使用脚本自身的工作目录</li>}
                  </ol>
                </div>
              ) : (
                script.workspace && (
                  <small>
                    工作区 ·{' '}
                    <WorkspaceSource
                      candidate={script.workspace}
                      flowId={script.flowId}
                      name={name}
                    />
                  </small>
                )
              )}
              <small>
                {preview.simplified?.environmentEntries?.length
                  ? '按环境变量配置加载'
                  : (preview.environmentSet?.name ??
                    (script.environmentId
                      ? name.environment(script.environmentId)
                      : '项目公共变量'))}
                {script.serviceId && ` · ${name.service(script.serviceId)}`}
              </small>
            </div>
          ))}
        </section>
      )}
      {!!plan?.settings.length && (
        <details className="graph-field-card" open>
          <summary>生效配置</summary>
          <dl className="execution-plan-table">
            {plan.settings.map((entry, index) => (
              <div key={`${scopeKey(entry)}:${entry.field}:${index}`}>
                <dt>
                  {fieldName(entry.field)}
                  <small>
                    {name.node(entry)} · {sourceName(entry.source)}
                  </small>
                </dt>
                <dd>
                  <code>{settingValue(entry.value)}</code>
                </dd>
              </div>
            ))}
          </dl>
        </details>
      )}
      {!!plan?.variables.length && (
        <details className="graph-field-card">
          <summary>生效变量 · {plan.variables.length} 项</summary>
          <dl className="execution-plan-table">
            {plan.variables.map((entry, index) => (
              <div key={`${scopeKey(entry)}:${entry.key}:${index}`}>
                <dt>
                  <code>{entry.key}</code>
                  <small>
                    {name.node(entry)} · {sourceName(entry.source)}
                  </small>
                </dt>
                <dd>
                  {entry.sensitive ? '敏感引用' : (entry.value ?? '普通变量')}
                  {!!entry.overriddenSources?.length && (
                    <small>覆盖 {entry.overriddenSources.map(sourceName).join('、')}</small>
                  )}
                </dd>
              </div>
            ))}
          </dl>
        </details>
      )}
      {!!deliveries.length && (
        <section>
          <h4>归档产物与发布条件</h4>
          {deliveries.map((delivery, index) => (
            <div className="execution-plan-row" key={`${scopeKey(delivery)}:${index}`}>
              <strong>{name.node(delivery) || '交付节点'}</strong>
              {(delivery.serviceId || delivery.environmentId) && (
                <small>
                  {[
                    delivery.serviceId && name.service(delivery.serviceId),
                    delivery.environmentId && name.environment(delivery.environmentId),
                  ]
                    .filter(Boolean)
                    .join(' · ')}
                </small>
              )}
              {delivery.method && <small>发布方式 · {settingValue(delivery.method)}</small>}
              {delivery.composeTemplate ? (
                <small>
                  Compose 模板 ·{' '}
                  {delivery.composeTemplate.source === 'REPOSITORY_FILE' ? (
                    <>
                      {name.repository(delivery.composeTemplate.repositoryId)} ·{' '}
                      <code>{delivery.composeTemplate.path}</code> ·{' '}
                      <code>{delivery.composeTemplate.commitSha}</code>
                    </>
                  ) : (
                    '产物存档模板'
                  )}{' '}
                  · SHA-256 <code>{delivery.composeTemplate.checksum}</code>
                </small>
              ) : delivery.composeSource?.kind === 'ARTIFACT' ? (
                <small>读取实际产物中的存档 Compose 模板。</small>
              ) : null}
              <DeliveryArtifacts delivery={delivery} projectId={project.id} name={name} />
              {delivery.rollbackBaseline && Object.keys(delivery.rollbackBaseline).length > 0 && (
                <div className="heading-actions">
                  <small>回滚基线</small>
                  {Object.entries(delivery.rollbackBaseline).map(([serverId, recordId]) => (
                    <a
                      key={serverId}
                      className="text-link"
                      href={
                        '#' +
                        deliveryPath(project.id, 'deployments', { recordId, origin, originQuery })
                      }
                    >
                      {plan?.targets
                        .flatMap(({ servers }) => servers)
                        .find(({ id }) => id === serverId)?.name ?? serverId}
                    </a>
                  ))}
                </div>
              )}
              {!plan?.targets.some((target) => scopeKey(target) === scopeKey(delivery)) &&
                !!delivery.serverIds?.length && (
                  <span>目标服务器 · {delivery.serverIds.join('、')}</span>
                )}
            </div>
          ))}
        </section>
      )}
      {!!plan?.deferred.length && (
        <section>
          <h4>运行中才会取得的值</h4>
          <ul className="execution-plan-list">
            {plan.deferred.map((binding, index) => (
              <li key={`${scopeKey(binding)}:${binding.field}:${index}`}>
                {name.node(binding)} · {fieldName(binding.field)}
                {binding.producerNodeId &&
                  ` ← ${name.node({ ...binding, nodeName: undefined, nodeId: binding.producerNodeId })}`}
                {binding.producerField && ` / ${binding.producerField}`}
              </li>
            ))}
          </ul>
        </section>
      )}
    </div>
  );
}

function reviewRows(preview: Preview, project: ProjectDetail) {
  const plan = preview.executionPlan;
  const name = names({ project, preview });
  const rows = new Map<string, { title: string; value: string }>();
  const add = (category: string, scope: NodeScope, field: string, label: string, value: string) => {
    const key = `${category}:${scopeKey(scope)}:${field}`;
    const title = [name.node(scope), label].filter(Boolean).join(' · ');
    const existing = rows.get(key);
    rows.set(key, { title, value: existing ? `${existing.value}\n${value}` : value });
  };
  const workspace = preview.simplified?.workspaceSource;
  if (workspace) {
    add(
      'artifacts',
      {},
      'workspaceArtifactId',
      '工作区来源',
      workspace.kind === 'NEW'
        ? '新工作区'
        : `历史目录 · ${workspace.artifactId} · 运行 ${workspace.runId}`,
    );
  }
  const orderedEnvironment = preview.simplified?.environmentEntries ?? [];
  if (orderedEnvironment.length)
    orderedEnvironment.forEach((entry, index) =>
      add(
        'variables',
        {},
        'environment-' + index,
        `环境变量加载顺序 · ${index + 1}`,
        entry.kind === 'SET'
          ? `变量集合 · ${entry.name} · 修订 ${entry.revision}`
          : entry.kind === 'FILE'
            ? `文件 · ${name.repository(entry.repositoryId)} · ${entry.path} · ${entry.commitSha}`
            : `单个变量 · ${entry.key}${entry.isSecret ? ' · 敏感' : ''}`,
      ),
    );
  else
    add(
      'variables',
      {},
      'environmentSet',
      '入口变量集合',
      preview.environmentSet
        ? `${preview.environmentSet.name} · 修订 ${preview.environmentSet.revision}`
        : '使用项目公共变量',
    );
  for (const target of plan?.targets ?? []) {
    const members = target.servers.map((server) =>
      [server.name, address(server.host, server.port)].filter(Boolean).join(' '),
    );
    add(
      'targets',
      target,
      target.purpose,
      targetName(target.purpose),
      [sourceName(target.source), targetGroups(target), ...members, targetPolicy(target)]
        .filter(Boolean)
        .join(' · '),
    );
  }
  for (const entry of plan?.settings ?? [])
    add(
      'settings',
      entry,
      entry.field,
      fieldName(entry.field),
      `${settingValue(entry.value)} · ${sourceName(entry.source)}`,
    );
  for (const file of plan?.environmentFiles ?? [])
    add(
      'files',
      file,
      'path',
      '环境文件',
      [
        file.path,
        file.mappingKey && `映射键 ${file.mappingKey}`,
        name.repository(file.repositoryId),
        file.commitSha,
        fileStatus(file),
        sourceName(file.source),
      ]
        .filter(Boolean)
        .join(' · '),
    );
  for (const variable of plan?.variables ?? [])
    add(
      'variables',
      variable,
      variable.key,
      variable.key,
      [
        sourceName(variable.source),
        variable.sensitive ? '敏感引用' : (variable.value ?? '普通变量'),
        variable.overriddenSources?.map(sourceName).join('、'),
      ]
        .filter(Boolean)
        .join(' · '),
    );
  for (const checkout of preview.checkouts ?? [])
    add(
      'checkouts',
      checkout,
      'commit',
      '源码与检出方式',
      [
        name.repository(checkout.repositoryId),
        checkout.branch ?? checkout.tag,
        checkout.commitSha,
        checkout.submodules?.map((m) => m.path + ' ' + m.commitSha).join('、'),
        checkout.lfs && `LFS ${checkout.lfs.files} 个文件 / ${checkout.lfs.bytes} 字节`,
        checkoutModeLabel(checkout),
      ]
        .filter(Boolean)
        .join(' · '),
    );
  for (const gate of previewGates(preview))
    add(
      'policies',
      { ...gate, nodeName: gate.name },
      gate.kind,
      graphNodeLabels[gate.kind],
      gate.buildNodeId
        ? `构建源码 · ${name.node({ flowId: gate.flowId, nodeId: gate.buildNodeId })}`
        : gate.releaseNodeId
          ? name.node({ flowId: gate.flowId, nodeId: gate.releaseNodeId })
          : releaseStepNotes[gate.kind],
    );
  for (const delivery of preview.deliveries ?? []) {
    for (const [serverId, recordId] of Object.entries(delivery.rollbackBaseline ?? {}))
      add('policies', delivery, `rollback:${serverId}`, '回滚基线', `${serverId} · ${recordId}`);
    const choices = artifactChoices(delivery);
    for (const source of choices) {
      if (source.nodeId)
        add(
          'artifacts',
          delivery,
          'producer',
          '本次执行产出',
          [name.node(source), source.fieldId, source.commitSha].filter(Boolean).join(' · '),
        );
      for (const artifact of artifactRows(source))
        add(
          'artifacts',
          delivery,
          'archive',
          '已固定的历史产物',
          [
            artifact.name,
            artifact.id,
            artifact.type ?? artifact.kind,
            artifact.digest ?? artifact.checksum,
          ]
            .filter(Boolean)
            .join(' · '),
        );
      if (delivery.requireCodeReview)
        add(
          'policies',
          delivery,
          'review',
          '源码审核',
          [
            sourceReviewStatus(source),
            ...(source.sourceReviews ?? []).map(
              ({ repositoryId, commitSha }) => `${name.repository(repositoryId)} · ${commitSha}`,
            ),
          ].join(' · '),
        );
    }
    if (choices.length && delivery.requireApproval)
      add('policies', delivery, 'approval', '发布审批', '需要审批');
  }
  return rows;
}

export function ExecutionPlanChanges({
  previous,
  current,
  sections,
  project,
}: {
  previous: Preview;
  current?: Preview;
  sections: string[];
  project: ProjectDetail;
}) {
  const changed = new Set(sections.map(planSectionName));
  if (previous.planSections && current?.planSections) {
    for (const field of new Set([
      ...Object.keys(previous.planSections),
      ...Object.keys(current.planSections),
    ])) {
      if (previous.planSections[field] !== current.planSections[field])
        changed.add(planSectionName(field));
    }
  }
  const before = reviewRows(previous, project);
  const after = current && reviewRows(current, project);
  const rows = after
    ? [...new Set([...before.keys(), ...after.keys()])].flatMap((key) => {
        const previous = before.get(key);
        const next = after.get(key);
        if (previous?.value === next?.value) return [];
        return [
          {
            key,
            title: next?.title ?? previous?.title,
            before: previous?.value ?? '未设置',
            after: next?.value ?? '已移除',
          },
        ];
      })
    : [];
  return (
    <div className="execution-plan-changes" role="status">
      <strong>{current ? '与上一次预览相比' : '执行计划已变化'}</strong>
      {changed.size > 0 && <p>涉及 {Array.from(changed).join('、')}</p>}
      {rows.length > 0 && (
        <ul className="execution-plan-list">
          {rows.map((row) => (
            <li key={row.key}>
              <strong>{row.title}</strong>
              <dl className="execution-plan-before-after">
                <div>
                  <dt>原计划</dt>
                  <dd>{row.before}</dd>
                </div>
                <div>
                  <dt>新计划</dt>
                  <dd>{row.after}</dd>
                </div>
              </dl>
            </li>
          ))}
        </ul>
      )}
      <p>{current ? '请核对新计划后确认启动。' : '请重新预览，再确认启动。'}</p>
    </div>
  );
}
