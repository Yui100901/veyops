import '../../delivery/delivery-filters.css';
import { useEffect, useState, type FormEvent } from 'react';
import { ClipboardCheck, ListChecks, Plus } from 'lucide-react';
import { api, formatTime, message, navigate, post, useResource } from '../../../api';
import {
  DeleteIconButton,
  Empty,
  ErrorBanner,
  Loading,
  RefreshButton,
  Section,
} from '../../../components';
import type { ProjectDetail, Server, User } from '../../../models';
import {
  ArtifactDownload,
  ArtifactOrigins,
  ArtifactStatus,
  artifactInstanceId,
  artifactKindLabel,
  artifactLogicalId,
  artifactVerificationLabels,
  type Artifact,
  type ArtifactRef,
} from '../../delivery/Delivery';
import { deliveryPath, type DeliveryScope } from '../../delivery/delivery-route';
import { ArtifactRetentionPolicy } from '../../delivery/ArtifactRetention';
import { graphKey, type GraphDocument } from '../../execution-graph/execution-graph-definition';
import { simplifiedModel } from '../../execution-graph/simplified-flow';
import {
  flowArtifactRunFields,
  graphStartReadiness,
  graphWorkbenchPath,
  releaseArtifactInput,
} from '../../execution-graph/graph-workbench-context';
import type { EnvironmentSetSummary } from '../environments/ProjectEnvironmentSets';
import { serverResourceHref } from '../../infrastructure/server-resource-route';
import {
  artifactDefinitionAvailableForService,
  artifactDefinitionKinds,
  artifactDefinitionLabel,
  useProjectArtifactDefinitions,
  type ArtifactDefinition,
} from './ArtifactDefinitionPicker';
import { ProjectArtifactDefinitionPage } from './ProjectArtifactDefinitionPage';
import { ImageRebuildButton } from '../../images/ImageRebuild';
import './project-artifacts.css';

interface ArtifactDetail {
  artifactId: string;
  instances: Artifact[];
}

function ArtifactReleaseChoices({
  project,
  artifactId,
  artifact,
  artifactDefinition,
  scope,
}: {
  project: ProjectDetail;
  artifactId: string;
  artifact: Artifact;
  artifactDefinition?: ArtifactDefinition;
  scope: DeliveryScope;
}) {
  const path = `/projects/${encodeURIComponent(project.id)}/execution-graph`;
  const graph = useResource<Pick<GraphDocument, 'publishedVersion'>>(path);
  const version = graph.data?.publishedVersion;
  const published = useResource<{ version: number; definition: GraphDocument['draft'] }>(
    version ? path + '/versions/' + version : null,
  );
  const artifactKind = artifact.kind ?? artifact.artifactType;
  const artifactType =
    artifactKind === 'FILE' || artifactKind === 'DIRECTORY' || artifactKind === 'DOCKER_IMAGE'
      ? artifactKind
      : undefined;
  const serviceId =
    scope.serviceId ||
    (!artifactDefinition && project.services.some(({ id }) => id === artifact.serviceId)
      ? artifact.serviceId
      : undefined);
  const definition = published.data?.definition;
  const flows =
    definition?.canvas?.model === simplifiedModel
      ? definition.flows.flatMap((flow) => {
          const release = flow.nodes.find(({ type }) => type === 'START')?.start?.release;
          const targetService = release?.serviceId;
          const graphScope = { serviceId: serviceId || targetService || undefined };
          if (graphStartReadiness(flow, graphScope, project).status === 'CONTEXT_MISMATCH')
            return [];
          const modernFields = artifact.artifactDefinitionId
            ? flowArtifactRunFields(flow, artifact.artifactDefinitionId)
            : [];
          if (modernFields.length)
            return modernFields.map((field) => ({ flow, field, graphScope }));
          const field = releaseArtifactInput(flow, artifactType);
          if (
            (release?.artifactDefinitionId &&
              release.artifactDefinitionId !== artifact.artifactDefinitionId) ||
            (artifactDefinition &&
              !artifactDefinitionAvailableForService(artifactDefinition, targetService))
          )
            return [];
          return field ? [{ flow, field, graphScope }] : [];
        })
      : [];
  return (
    <details className="artifact-version-disclosure" open>
      <summary>使用此产物启动执行流</summary>
      <div className="artifact-version-disclosure-body">
        <ErrorBanner
          error={graph.error || published.error}
          retry={graph.error ? graph.reload : published.reload}
        />
        {graph.loading || published.loading ? (
          <Loading />
        ) : flows?.length ? (
          <div className="row-actions artifact-version-flow-actions">
            {flows.map(({ flow, field, graphScope }) => (
              <a
                key={flow.id + ':' + field.id}
                className="button secondary small"
                href={
                  '#' +
                  graphWorkbenchPath(project.id, {
                    ...graphScope,
                    pane: 'run',
                    start: flow.id,
                    field: field.id,
                    artifactId: artifact.artifactDefinitionId
                      ? artifactInstanceId(artifact)
                      : artifactId,
                    artifactType,
                    version: published.data?.version,
                    deliveryTab: 'artifacts',
                    recordId: artifactId,
                  })
                }
              >
                {flow.name}
                {field.name.startsWith('产物版本 · ') &&
                  ' · ' + field.name.slice('产物版本 · '.length)}
              </a>
            ))}
          </div>
        ) : (
          !graph.error &&
          !published.error && <p className="field-note">暂无可以接收此产物的已发布执行流。</p>
        )}
      </div>
    </details>
  );
}

interface CleanupInstance {
  artifactId: string;
  instanceId: string;
  location?: string | { path?: string; kind?: string };
  path?: string | null;
  ownership?: 'MANAGED' | 'EXTERNAL';
  action?: 'REMOVE' | 'DETACH';
  eligible?: boolean;
  status: string;
  reason?: string;
}

interface CleanupPlan {
  planDigest: string;
  instances: CleanupInstance[];
  eligibleCount: number;
}

interface CleanupJob {
  id: string;
  status: string;
  instances: CleanupInstance[];
}

const cleanupLabels: Record<string, string> = {
  QUEUED: '待处理',
  PENDING: '待处理',
  RUNNING: '清理中',
  CLEANING: '清理中',
  DELETED: '已清理',
  RETAINED: '已保留',
  DETACHED: '已解除引用',
  SUCCESS: '已完成',
  COMPLETE: '已完成',
  FAILED: '清理失败',
  PARTIAL_FAILED: '部分失败',
  NEEDS_ATTENTION: '待核查',
  RETRY: '可重试',
  RETRYABLE: '可重试',
  ...artifactVerificationLabels,
};

function artifactPath(projectId: string, scope: DeliveryScope) {
  return deliveryPath(projectId, 'artifacts', scope);
}

function sourceHref(projectId: string, artifact: Artifact, scope: DeliveryScope) {
  if (!artifact.graphRunId) return undefined;
  return (
    '#' +
    graphWorkbenchPath(projectId, {
      run: artifact.graphRunId,
      node: artifact.graphNodeId ?? undefined,
      recordId: artifactLogicalId(artifact),
      deliveryTab: 'artifacts',
      origin: scope.origin ?? undefined,
      originQuery: scope.originQuery ?? undefined,
    })
  );
}

function artifactTitle(artifact: Artifact) {
  return (
    artifact.displayName ??
    (artifact.name || artifactKindLabel(artifact.kind ?? artifact.artifactType))
  );
}

function serviceName(project: ProjectDetail, id?: string | null) {
  if (!id) return '无关联服务';
  return (
    [...project.services, ...(project.archivedServices ?? [])].find((service) => service.id === id)
      ?.name ?? id
  );
}

function ArtifactOwnership({
  project,
  definition,
}: {
  project: ProjectDetail;
  definition: ArtifactDefinition;
}) {
  return definition.serviceIds.length ? (
    <div className="artifact-ownership">
      {definition.serviceIds.map((id) => (
        <span key={id} className="tag">
          {serviceName(project, id)}
        </span>
      ))}
    </div>
  ) : (
    <span className="tag">项目产物</span>
  );
}

function artifactLocation(artifact: Artifact, serverNames?: ReadonlyMap<string, string>) {
  const physical = artifact.physical;
  if (physical?.location === 'REGISTRY') return 'Registry';
  const serverId = artifact.serverId ?? physical?.serverId;
  return serverId ? artifact.serverName || serverNames?.get(serverId) || serverId : '管理端';
}

const filters = [
  'serviceId',
  'environmentSetId',
  'serverId',
  'kind',
  'verificationStatus',
  'ref',
  'repositoryId',
] as const;
const artifactPageSize = 100;

function SelectFilter({
  label,
  name,
  value,
  options,
}: {
  label: string;
  name: string;
  value?: string | null;
  options: { id: string; name: string }[];
}) {
  return (
    <label>
      {label}
      <select name={name} defaultValue={value ?? ''}>
        <option value="">全部</option>
        {value && !options.some(({ id }) => id === value) && (
          <option value={value}>历史引用</option>
        )}
        {options.map(({ id, name }) => (
          <option value={id} key={id}>
            {name}
          </option>
        ))}
      </select>
    </label>
  );
}

function ProjectArtifactCatalog({
  project,
  user,
  scope,
}: {
  project: ProjectDetail;
  user: User;
  scope: DeliveryScope;
}) {
  const definitions = useProjectArtifactDefinitions(project.id);
  const [policy, setPolicy] = useState(false);
  const canEdit = !project.archived && user.role !== 'VIEWER';
  const visible = (definitions.data ?? []).filter(
    (item) =>
      artifactDefinitionAvailableForService(item, scope.serviceId) &&
      (!scope.kind || scope.kind === item.kind),
  );
  function apply(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    const form = new FormData(event.currentTarget);
    const kind = String(form.get('kind') ?? '');
    navigate(artifactPath(project.id, { ...scope, kind }));
  }

  return (
    <Section
      title="构建产物"
      className="project-artifacts"
      action={
        <div className="heading-actions">
          {canEdit && (
            <a
              className="button primary small"
              href={'#' + artifactPath(project.id, { ...scope, artifactForm: 'new' })}
            >
              <Plus size={15} aria-hidden="true" /> 新建产物
            </a>
          )}
          {!project.archived && user.role === 'ADMIN' && (
            <button
              type="button"
              className="button secondary small"
              onClick={() => setPolicy(true)}
            >
              {scope.serviceId ? '服务保留策略' : '项目保留策略'}
            </button>
          )}
          <RefreshButton onClick={definitions.reload} />
        </div>
      }
    >
      <form
        className="delivery-filters artifact-filters"
        onSubmit={apply}
        key={JSON.stringify([scope.serviceId, scope.kind])}
      >
        <SelectFilter
          label="类型"
          name="kind"
          value={scope.kind}
          options={artifactDefinitionKinds.map((id) => ({ id, name: artifactKindLabel(id) }))}
        />
        <div className="workbench-actions">
          <button className="button secondary small" type="submit">
            应用筛选
          </button>
          <a
            className="text-link"
            href={'#' + artifactPath(project.id, { ...scope, unclassified: 'true' })}
          >
            历史未归类版本
          </a>
        </div>
      </form>
      <ErrorBanner error={definitions.error} retry={definitions.reload} />
      {definitions.loading ? (
        <Loading />
      ) : visible.length ? (
        <div className="table-scroll">
          <table>
            <thead>
              <tr>
                <th>显示名称</th>
                <th>标识</th>
                <th>类型</th>
                <th>相对路径</th>
                <th>操作</th>
              </tr>
            </thead>
            <tbody>
              {visible.map((item) => (
                <tr key={item.id}>
                  <td>
                    <a
                      className="text-link artifact-object-name"
                      href={
                        '#' + artifactPath(project.id, { ...scope, artifactDefinitionId: item.id })
                      }
                    >
                      {item.name}
                    </a>
                    {item.description && (
                      <small className="cell-detail artifact-object-name">{item.description}</small>
                    )}
                  </td>
                  <td>
                    <code className="artifact-object-name">{item.slug}</code>
                  </td>
                  <td>{artifactKindLabel(item.kind)}</td>
                  <td>
                    <code className="artifact-object-name">{item.relativePath ?? '—'}</code>
                  </td>
                  <td>
                    <div className="heading-actions">
                      <a
                        className="button secondary small"
                        href={
                          '#' +
                          artifactPath(project.id, { ...scope, artifactDefinitionId: item.id })
                        }
                        aria-label={'查看版本 · ' + artifactDefinitionLabel(item)}
                      >
                        查看版本
                      </a>
                      {canEdit && (
                        <a
                          className="button secondary small edit-action"
                          href={
                            '#' +
                            artifactPath(project.id, {
                              ...scope,
                              artifactDefinitionId: item.id,
                              artifactForm: 'edit',
                            })
                          }
                          aria-label={'编辑产物 · ' + artifactDefinitionLabel(item)}
                        >
                          编辑
                        </a>
                      )}
                    </div>
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      ) : (
        !definitions.error && (
          <Empty
            title={scope.serviceId || scope.kind ? '没有匹配的产物' : '暂无产物定义'}
            description={
              scope.serviceId || scope.kind
                ? '调整筛选条件可查看其他产物。'
                : '先定义产物的显示名称和标识，再在执行流中选择该产物。'
            }
          />
        )
      )}
      {policy && (
        <ArtifactRetentionPolicy
          scope={{ projectId: project.id, serviceId: scope.serviceId ?? undefined }}
          onClose={() => setPolicy(false)}
        />
      )}
    </Section>
  );
}

function ProjectArtifactList({
  project,
  user,
  scope,
}: {
  project: ProjectDetail;
  user: User;
  scope: DeliveryScope;
}) {
  const [policy, setPolicy] = useState(false);
  const definitions = useProjectArtifactDefinitions(
    project.id,
    Boolean(scope.artifactDefinitionId),
  );
  const definition = definitions.data?.find(({ id }) => id === scope.artifactDefinitionId);
  const suites = useResource<EnvironmentSetSummary[]>(
    '/projects/' + project.id + '/environment-sets',
  );
  const servers = useResource<Server[]>('/servers');
  const query = new URLSearchParams({ projectId: project.id, limit: String(artifactPageSize) });
  for (const key of [...filters, 'environmentId', 'pipelineRunId', 'taskId', 'cursor'] as const)
    if (scope[key]) query.set(key, scope[key]);
  if (scope.commit) query.set('commitSha', scope.commit);
  if (scope.artifactDefinitionId) query.set('artifactDefinitionId', scope.artifactDefinitionId);
  if (scope.unclassified) query.set('unclassified', scope.unclassified);
  const records = useResource<Artifact[]>('/artifacts?' + query);
  const groups = new Map<string, Artifact[]>();
  for (const artifact of records.data ?? []) {
    const id = artifactLogicalId(artifact);
    const group = groups.get(id);
    if (group) group.push(artifact);
    else groups.set(id, [artifact]);
  }
  const serverNames = new Map((servers.data ?? []).map(({ id, name }) => [id, name]));
  const routeScope = { origin: scope.origin, originQuery: scope.originQuery };
  const versionScope = {
    ...routeScope,
    artifactDefinitionId: scope.artifactDefinitionId,
    unclassified: scope.unclassified,
  };
  const narrowed = [...query.keys()].some(
    (key) => !['projectId', 'limit', 'artifactDefinitionId', 'unclassified'].includes(key),
  );

  function apply(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    const fields = new FormData(event.currentTarget);
    const values = Object.fromEntries(
      [...filters.filter((key) => key !== 'serviceId'), 'commit'].map((key) => [
        key,
        String(fields.get(key) ?? '').trim(),
      ]),
    );
    navigate(artifactPath(project.id, { ...scope, ...values, cursor: undefined }));
  }
  return (
    <Section
      title={definition?.name ?? (scope.unclassified ? '历史未归类版本' : '产物版本')}
      action={
        <div className="heading-actions">
          <a
            className="button secondary small"
            href={'#' + artifactPath(project.id, { ...routeScope, serviceId: scope.serviceId })}
          >
            返回产物列表
          </a>
          {!project.archived && user.role === 'ADMIN' && (
            <button
              className="button secondary small"
              type="button"
              onClick={() => setPolicy(true)}
            >
              {scope.serviceId ? '服务保留策略' : '项目保留策略'}
            </button>
          )}
          <RefreshButton onClick={records.reload} />
        </div>
      }
      className="project-artifacts"
    >
      {definition && (
        <div className="artifact-catalog-summary">
          <span>
            标识 <code>{definition.slug}</code>
          </span>
          <span>
            项目内完整标识 <code>{definition.qualifiedIdentifier}</code>
          </span>
          <span>{artifactKindLabel(definition.kind)}</span>
          {definition.relativePath && <code>{definition.relativePath}</code>}
          <ArtifactOwnership project={project} definition={definition} />
          {definition.description && <span>{definition.description}</span>}
        </div>
      )}
      <ErrorBanner error={definitions.error} retry={definitions.reload} />
      <form className="delivery-filters artifact-filters" onSubmit={apply} key={query.toString()}>
        <SelectFilter
          label="变量集合"
          name="environmentSetId"
          value={scope.environmentSetId}
          options={suites.data ?? []}
        />
        <SelectFilter
          label="源码仓库"
          name="repositoryId"
          value={scope.repositoryId}
          options={project.repositories}
        />
        <SelectFilter
          label="实物服务器"
          name="serverId"
          value={scope.serverId}
          options={servers.data ?? []}
        />
        <SelectFilter
          label="类型"
          name="kind"
          value={scope.kind}
          options={['FILE', 'DIRECTORY', 'DOCKER_IMAGE'].map((id) => ({
            id,
            name: artifactKindLabel(id),
          }))}
        />
        <SelectFilter
          label="验证状态"
          name="verificationStatus"
          value={scope.verificationStatus}
          options={Object.entries(artifactVerificationLabels).map(([id, name]) => ({ id, name }))}
        />
        <label>
          Git ref <input name="ref" defaultValue={scope.ref ?? ''} placeholder="refs/heads/main" />
        </label>
        <label>
          提交 SHA{' '}
          <input name="commit" pattern="[0-9a-fA-F]{1,64}" defaultValue={scope.commit ?? ''} />
        </label>
        <button className="button secondary small" type="submit">
          应用筛选
        </button>
        {narrowed && (
          <a className="text-link" href={'#' + artifactPath(project.id, versionScope)}>
            清除筛选
          </a>
        )}
      </form>
      <ErrorBanner error={records.error} retry={records.reload} />
      {records.loading ? (
        <Loading />
      ) : !groups.size ? (
        <Empty
          title="没有匹配的产物版本"
          description={
            narrowed ? '可调整筛选条件后重新查看。' : '执行流登记的产物版本将在这里显示。'
          }
        />
      ) : (
        <div className="table-scroll">
          <table>
            <thead>
              <tr>
                <th>版本</th>
                <th>构建来源 / 变量集合</th>
                <th>实际位置和状态</th>
                <th>源码</th>
                <th>创建时间</th>
                <th>操作</th>
              </tr>
            </thead>
            <tbody>
              {[...groups].map(([id, instances]) => {
                const artifact = instances[0]!;
                const source = sourceHref(project.id, artifact, scope);
                return (
                  <tr key={id}>
                    <td>
                      <strong className="table-name">
                        {definition ? (
                          <code title={id}>{id.slice(0, 8)}</code>
                        ) : (
                          artifactTitle(artifact)
                        )}
                      </strong>
                      <small className="cell-detail">
                        {artifactKindLabel(artifact.kind ?? artifact.artifactType)} ·{' '}
                        {instances.length} 个实例
                      </small>
                      {artifact.temporary && <span className="tag">运行内临时产物</span>}
                    </td>
                    <td>
                      {serviceName(project, artifact.serviceId)}
                      {artifact.environmentSet && (
                        <small className="cell-detail">
                          {artifact.environmentSet.name} · 修订 {artifact.environmentSet.revision}
                        </small>
                      )}
                    </td>
                    <td>
                      {instances.slice(0, 3).map((item) => (
                        <div className="artifact-instance-line" key={artifactInstanceId(item)}>
                          <span>{artifactLocation(item, serverNames)}</span>
                          <ArtifactStatus artifact={item} />
                        </div>
                      ))}
                      {instances.length > 3 && (
                        <small className="muted">还有 {instances.length - 3} 个实例</small>
                      )}
                    </td>
                    <td>
                      {artifact.sourceCommit ? (
                        <code title={artifact.sourceCommit}>
                          {artifact.sourceCommit.slice(0, 12)}
                        </code>
                      ) : (
                        '—'
                      )}
                    </td>
                    <td className="nowrap">{formatTime(artifact.createdAt)}</td>
                    <td>
                      <div className="heading-actions">
                        <a
                          className="button secondary small"
                          href={'#' + artifactPath(project.id, { ...scope, recordId: id })}
                        >
                          查看详情
                        </a>
                        {source && (
                          <a className="text-link" href={source}>
                            来源运行
                          </a>
                        )}
                      </div>
                    </td>
                  </tr>
                );
              })}
            </tbody>
          </table>
        </div>
      )}
      {(scope.cursor || records.data?.length === artifactPageSize) && (
        <div className="heading-actions">
          {scope.cursor && (
            <a
              className="button secondary small"
              href={'#' + artifactPath(project.id, { ...scope, cursor: undefined })}
            >
              返回第一页
            </a>
          )}
          {records.data?.length === artifactPageSize && (
            <a
              className="button secondary small"
              href={
                '#' +
                artifactPath(project.id, {
                  ...scope,
                  cursor: artifactInstanceId(records.data.at(-1)!),
                })
              }
            >
              下一页
            </a>
          )}
        </div>
      )}
      {policy && (
        <ArtifactRetentionPolicy
          scope={{ projectId: project.id, serviceId: scope.serviceId ?? undefined }}
          onClose={() => setPolicy(false)}
        />
      )}
    </Section>
  );
}

function Details({
  project,
  user,
  scope,
  id,
}: {
  project: ProjectDetail;
  user: User;
  scope: DeliveryScope;
  id: string;
}) {
  const detail = useResource<ArtifactDetail>('/artifacts/' + encodeURIComponent(id));
  const [busy, setBusy] = useState('');
  const [error, setError] = useState('');
  const [plan, setPlan] = useState<{ data: CleanupPlan; refs: ArtifactRef[]; key: string }>();
  const [latestJob, setLatestJob] = useState<CleanupJob>();
  const [settledJobId, setSettledJobId] = useState<string>();
  const canVerify = !project.archived && user.role !== 'VIEWER';
  const canManage = canVerify && user.role === 'ADMIN';
  const jobId = canManage ? scope.cleanupJob || latestJob?.id : undefined;
  const jobPath = jobId ? '/artifact-retention/jobs/' + encodeURIComponent(jobId) : null;
  const jobResource = useResource<CleanupJob>(jobPath, jobId && settledJobId !== jobId ? 2000 : 0);
  const job = jobResource.data ?? latestJob;
  const jobState = job?.status;
  const reloadDetail = detail.reload;
  useEffect(() => {
    if (
      jobId &&
      settledJobId !== jobId &&
      jobState &&
      !['QUEUED', 'PENDING', 'RUNNING'].includes(jobState)
    ) {
      setSettledJobId(jobId);
      void reloadDetail();
    }
  }, [jobId, jobState, reloadDetail, settledJobId]);
  const instances = detail.data?.instances ?? [];
  const artifactId = detail.data?.artifactId ?? id;
  const artifact = instances[0];
  const definitions = useProjectArtifactDefinitions(
    project.id,
    Boolean(artifact?.artifactDefinitionId),
  );
  const artifactDefinition = definitions.data?.find(
    ({ id }) => id === artifact?.artifactDefinitionId,
  );

  async function submit(key: string, action: () => Promise<void>) {
    if (busy) return;
    setBusy(key);
    setError('');
    try {
      await action();
    } catch (cause) {
      setError(message(cause));
    } finally {
      setBusy('');
    }
  }

  const back = (
    <a
      className="button secondary small"
      href={
        '#' +
        artifactPath(project.id, {
          ...scope,
          artifactDefinitionId: artifact?.artifactDefinitionId ?? scope.artifactDefinitionId,
          recordId: undefined,
          cleanupJob: undefined,
        })
      }
    >
      返回产物列表
    </a>
  );
  if (detail.loading && !artifact) return <Loading />;
  if (!artifact || instances.some((item) => item.projectId !== project.id))
    return (
      <Section title="产物详情" action={back} body="compact" className="artifact-version-detail">
        <ErrorBanner error={detail.error || '当前项目内没有这条产物记录。'} retry={detail.reload} />
      </Section>
    );

  const active = instances.filter(
    (item) => (!item.lifecycleState || item.lifecycleState === 'ACTIVE') && item.prunedAt == null,
  );
  const pinned = active.length > 0 && active.every((item) => item.pinnedAt != null);
  const source = sourceHref(project.id, artifact, scope);
  const verify = (instanceId?: string) =>
    submit(instanceId ?? 'verify', async () => {
      await post<ArtifactDetail>('/artifacts/' + encodeURIComponent(artifactId) + '/verify', {
        ...(instanceId ? { instanceIds: [instanceId] } : {}),
      });
      await detail.reload();
    });
  const previewCleanup = (instanceId?: string) =>
    submit('preview', async () => {
      setPlan(undefined);
      const refs = [{ artifactId, instanceId }];
      const data = await post<CleanupPlan>('/artifact-retention/preview', { artifacts: refs });
      setPlan({ data, refs, key: graphKey('artifact-cleanup') });
    });

  return (
    <>
      <Section
        title={artifactDefinition?.name ?? artifactTitle(artifact)}
        action={back}
        className="artifact-version-detail"
        body="compact"
      >
        <div className="artifact-detail-summary">
          <span>{artifactKindLabel(artifact.kind ?? artifact.artifactType)}</span>
          <span>{serviceName(project, artifact.serviceId)}</span>
          {artifact.environmentSet && (
            <span>
              {artifact.environmentSet.name} · 修订 {artifact.environmentSet.revision}
            </span>
          )}
          {artifact.temporary && <span className="tag">运行内临时产物</span>}
          {pinned && <span className="tag">已固定</span>}
        </div>
        <dl className="artifact-version-metadata">
          <div>
            <dt>产物 ID</dt>
            <dd>
              <code>{artifactId}</code>
            </dd>
          </div>
          {artifactDefinition && (
            <div>
              <dt>产物标识与归属</dt>
              <dd className="artifact-version-ownership">
                <a
                  className="text-link"
                  href={
                    '#' +
                    artifactPath(project.id, {
                      artifactDefinitionId: artifactDefinition.id,
                      origin: scope.origin,
                      originQuery: scope.originQuery,
                    })
                  }
                >
                  <code>{artifactDefinition.slug}</code>
                </a>
                <ArtifactOwnership project={project} definition={artifactDefinition} />
              </dd>
            </div>
          )}
          {artifactDefinition?.relativePath && (
            <div>
              <dt>定义路径</dt>
              <dd>
                <code>{artifactDefinition.relativePath}</code>
              </dd>
            </div>
          )}
          <div>
            <dt>生产节点</dt>
            <dd>
              {source ? (
                <a className="text-link" href={source}>
                  {[artifact.graphFlowName, artifact.graphNodeName].filter(Boolean).join(' / ') ||
                    '查看来源运行'}
                </a>
              ) : (
                '—'
              )}
            </dd>
          </div>
          <div className="artifact-version-sources">
            <dt>源码</dt>
            <dd>
              <ArtifactOrigins artifact={artifact} project={project} scope={scope} defaultOpen />
            </dd>
          </div>
        </dl>
        <div className="row-actions artifact-version-actions">
          {canVerify && active.some(({ physical }) => physical) && (
            <button
              className="button secondary small"
              type="button"
              disabled={!!busy}
              onClick={() => void verify()}
            >
              <ClipboardCheck size={15} />
              {busy === 'verify' ? '验证中…' : '验证全部实例'}
            </button>
          )}
          {canManage && active.length > 0 && !artifact.temporary && (
            <>
              <button
                className="button secondary small"
                type="button"
                disabled={!!busy}
                onClick={() =>
                  void submit('pin', async () => {
                    await api(
                      '/artifact-retention/artifacts/' + encodeURIComponent(artifactId) + '/pin',
                      {
                        method: 'PUT',
                        body: JSON.stringify({ pinned: !pinned }),
                      },
                    );
                    await detail.reload();
                  })
                }
              >
                {pinned ? '取消固定' : '固定保留'}
              </button>
              <button
                className="button secondary small"
                type="button"
                disabled={!!busy}
                onClick={() => void previewCleanup()}
              >
                <ListChecks size={15} />
                清理预览
              </button>
            </>
          )}
        </div>
        <ErrorBanner error={error || detail.error} />
        {canVerify && active.length > 0 && !artifact.temporary && (
          <ArtifactReleaseChoices
            project={project}
            artifactId={artifactId}
            artifact={active[0]!}
            artifactDefinition={artifactDefinition}
            scope={scope}
          />
        )}
        <details className="artifact-version-disclosure" open>
          <summary>
            实物实例 <span className="artifact-instance-count">{instances.length} 个</span>
          </summary>
          <div
            className="table-scroll artifact-version-table"
            role="region"
            aria-label="产物实物实例"
            tabIndex={0}
          >
            <table>
              <thead>
                <tr>
                  <th>实物位置</th>
                  <th>身份</th>
                  <th>验证</th>
                  <th className="artifact-instance-action-column">操作</th>
                </tr>
              </thead>
              <tbody>
                {instances.map((item) => {
                  const instanceId = artifactInstanceId(item);
                  const physical = item.physical;
                  const serverId = item.serverId ?? physical?.serverId;
                  const digest =
                    physical?.sha256 ??
                    physical?.imageId ??
                    physical?.digest ??
                    item.checksum ??
                    item.imageId ??
                    item.imageDigest;
                  return (
                    <tr key={instanceId}>
                      <td>
                        {serverId ? (
                          <a
                            className="text-link"
                            href={serverResourceHref({
                              serverId,
                              projectId: project.id,
                              returnPath: artifactPath(project.id, scope),
                            })}
                          >
                            {artifactLocation(item)}
                          </a>
                        ) : (
                          artifactLocation(item)
                        )}
                        <small className="cell-detail mono artifact-object-name">
                          {physical?.path || physical?.imageReference || item.storageKey}
                        </small>
                        {physical?.owner && (
                          <small className="cell-detail">
                            {physical.owner === 'MANAGED' ? '平台托管' : '外部引用'}
                          </small>
                        )}
                      </td>
                      <td>
                        <code className="artifact-object-name">{digest ?? '—'}</code>
                        {physical?.platform && (
                          <small className="cell-detail">{physical.platform}</small>
                        )}
                        <small className="cell-detail mono" title={instanceId}>
                          实例 {instanceId.slice(0, 8)}
                        </small>
                        {item.composeTemplate?.artifactId && (
                          <a
                            className="text-link cell-detail"
                            href={
                              '#' +
                              artifactPath(project.id, {
                                origin: scope.origin,
                                originQuery: scope.originQuery,
                                recordId: item.composeTemplate.artifactId,
                              })
                            }
                          >
                            查看关联的 Compose 文件版本
                          </a>
                        )}
                      </td>
                      <td>
                        <ArtifactStatus artifact={item} />
                        {item.verifiedAt && (
                          <small className="cell-detail">{formatTime(item.verifiedAt)}</small>
                        )}
                        {item.verificationReason && (
                          <small className="cell-detail">{item.verificationReason}</small>
                        )}
                      </td>
                      <td>
                        <div className="row-actions artifact-instance-actions">
                          <ArtifactDownload artifact={item} />
                          {(item.kind ?? item.artifactType) === 'DOCKER_IMAGE' && (
                            <ImageRebuildButton
                              projectId={project.id}
                              artifactId={instanceId}
                              canOperate={canVerify}
                            />
                          )}
                          {canVerify && physical && active.includes(item) && (
                            <button
                              className="button secondary small"
                              type="button"
                              disabled={!!busy}
                              onClick={() => void verify(instanceId)}
                            >
                              {busy === instanceId ? '验证中…' : '验证实例'}
                            </button>
                          )}
                          {canManage && !item.temporary && active.includes(item) && (
                            <DeleteIconButton
                              label={`清理实例 ${instanceId.slice(0, 8)}`}
                              disabled={!!busy}
                              onClick={() => void previewCleanup(instanceId)}
                            />
                          )}
                        </div>
                      </td>
                    </tr>
                  );
                })}
              </tbody>
            </table>
          </div>
        </details>
      </Section>
      {canManage && plan && (
        <Section title="核对清理影响" className="artifact-version-detail" body="compact">
          <p className="field-note">清理会再次检查引用和所有权，并保留产物和实例的历史记录。</p>
          <CleanupRows instances={plan.data.instances} />
          <div className="heading-actions">
            <button
              className="button danger small"
              type="button"
              disabled={!!busy || !plan.data.eligibleCount}
              onClick={() =>
                void submit('cleanup', async () => {
                  const result = await post<CleanupJob>('/artifact-retention/prune', {
                    artifacts: plan.refs,
                    planDigest: plan.data.planDigest,
                    idempotencyKey: plan.key,
                  });
                  setPlan(undefined);
                  setLatestJob(result);
                  navigate(
                    artifactPath(project.id, {
                      ...scope,
                      cleanupJob: result.id,
                      recordId: artifactId,
                    }),
                  );
                  await detail.reload();
                })
              }
            >
              确认清理 {plan.data.eligibleCount} 个实例
            </button>
            <button
              className="button secondary small"
              type="button"
              disabled={!!busy}
              onClick={() => setPlan(undefined)}
            >
              取消
            </button>
          </div>
        </Section>
      )}
      {canManage && jobPath && (
        <Section
          title="清理结果"
          className="artifact-version-detail"
          body="compact"
          action={
            <RefreshButton
              onClick={() => {
                void jobResource.reload();
                void detail.reload();
              }}
            />
          }
        >
          <ErrorBanner error={jobResource.error} retry={jobResource.reload} />
          {job ? (
            <>
              <p role="status">{cleanupLabels[job.status] ?? job.status}</p>
              <CleanupRows instances={job.instances} />
              {job.instances.some(({ status }) =>
                ['FAILED', 'RETRY', 'RETRYABLE', 'UNVERIFIABLE', 'NEEDS_ATTENTION'].includes(
                  status,
                ),
              ) && (
                <button
                  className="button secondary small"
                  type="button"
                  disabled={!!busy}
                  onClick={() =>
                    void submit('retry', async () => {
                      setLatestJob(await post<CleanupJob>(jobPath + '/retry'));
                      setSettledJobId(undefined);
                      await jobResource.reload();
                    })
                  }
                >
                  重试未完成实例
                </button>
              )}
            </>
          ) : jobResource.loading ? (
            <Loading />
          ) : null}
        </Section>
      )}
    </>
  );
}

function CleanupRows({ instances }: { instances: CleanupInstance[] }) {
  return (
    <div className="table-scroll">
      <table>
        <thead>
          <tr>
            <th>实例</th>
            <th>位置</th>
            <th>处置</th>
            <th>原因</th>
          </tr>
        </thead>
        <tbody>
          {instances.map((item) => (
            <tr key={item.instanceId}>
              <td>
                <code>{item.instanceId.slice(0, 8)}</code>
              </td>
              <td className="artifact-object-name">
                {item.path ||
                  (typeof item.location === 'string'
                    ? item.location
                    : item.location?.path || item.location?.kind || '—')}
              </td>
              <td>
                {item.eligible === undefined
                  ? (cleanupLabels[item.status] ?? item.status)
                  : item.eligible
                    ? item.action === 'DETACH'
                      ? '解除引用'
                      : '删除实物'
                    : '保留'}
              </td>
              <td>{item.reason || '—'}</td>
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  );
}

export function ProjectArtifacts({
  project,
  user,
  scope,
}: {
  project: ProjectDetail;
  user: User;
  scope: DeliveryScope;
}) {
  if (scope.artifactForm)
    return <ProjectArtifactDefinitionPage project={project} user={user} scope={scope} />;
  if (scope.recordId)
    return (
      <Details
        key={scope.recordId}
        project={project}
        user={user}
        scope={scope}
        id={scope.recordId}
      />
    );
  const showVersions =
    scope.artifactDefinitionId ||
    scope.unclassified ||
    scope.environmentId ||
    scope.pipelineRunId ||
    scope.taskId ||
    scope.commit ||
    scope.cursor ||
    filters.some((key) => key !== 'serviceId' && key !== 'kind' && scope[key]);
  return showVersions ? (
    <ProjectArtifactList project={project} user={user} scope={scope} />
  ) : (
    <ProjectArtifactCatalog project={project} user={user} scope={scope} />
  );
}
