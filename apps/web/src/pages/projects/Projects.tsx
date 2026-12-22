import { useModule } from '../../modules';
import { ProjectHistory } from '../access/TeamHistory';
import { useEffect, useRef, useState, type FormEvent } from 'react';
import { ChevronDown, ChevronUp, FolderGit2, Pencil, ScrollText, Play, Plus } from 'lucide-react';
import { ActionMenu } from '../../ActionMenu';
import {
  ApiError,
  formatTime,
  message,
  navigate,
  post,
  refreshResourceLists,
  useResource,
} from '../../api';
import { Modal, Empty, ErrorBanner, Loading, PageHeader, Status } from '../../components';
import type { User } from '../../models';
import { projectFilterParams, workspaceOrigin, type EntryOrigin } from '../../workspace-navigation';
import { graphKey } from '../execution-graph/execution-graph-definition';
import { graphWorkbenchPath } from '../execution-graph/graph-workbench-context';
import { simplifiedWorkspaceArtifactField } from '../execution-graph/simplified-flow';
import { ProjectAccessLinks, type ProjectAccessLink } from './ProjectAccessLinks';
import { DeliveryStatus, type DeliveryTarget } from './ProjectDeliveryStatus';
import {
  serviceMonitorLogPath,
  serviceMonitorPath,
} from '../service-monitor/service-monitor-route';
import { monitorStatusNames, type MonitorStatus } from '../service-monitor/monitor-activity';
import {
  projectEntryPath,
  projectCreationPath,
  projectResourcePath,
} from './project-workspace-route';
import './project-cards.css';

type ListedProject = {
  workspace?: { flows: boolean; delivery: boolean };
  id: string;
  name: string;
  slug: string;
  tags: string[];
  services: {
    id: string;
    name: string;
    addresses: ProjectAccessLink[];
    targets: DeliveryTarget[];
    flowAttempts?: {
      id: string;
      name: string;
      status: string;
      startedAt: number;
      finishedAt: number | null;
    }[];
    locations?: {
      monitorId: string;
      locationId: string;
      serverName: string;
      type: string;
      status: MonitorStatus;
      message: string | null;
      checkedAt: number | null;
      stale: boolean;
    }[];
  }[];
};
type Flow = {
  id: string;
  name: string;
  version?: number;
  inDraft: boolean;
  serviceIds: string[];
  hasRuntimeInputs?: boolean;
  allowedSources?: string[];
  needsArtifactInput?: boolean;
  needsWorkspaceInput?: boolean;
  supportsWorkspaceInput?: boolean;
  latestRun?: { id: string; status: string; createdAt: number };
};
type ProjectFlows = { projectId: string; hasDraftChanges: boolean; flows: Flow[] };
const servicePreviewLimit = 2;

function ProjectFlowRow({
  projectId,
  flow,
  origin,
  canEdit,
  busy,
  start,
}: {
  projectId: string;
  flow: Flow;
  origin: EntryOrigin;
  canEdit: boolean;
  busy: string;
  start: (projectId: string, flow: Flow) => Promise<void>;
}) {
  const { id, name, version, latestRun, inDraft } = flow;
  const href = (options: Parameters<typeof graphWorkbenchPath>[1]) =>
    '#' + graphWorkbenchPath(projectId, { ...origin, ...options });
  const draftHref = href({ pane: 'draft', start: id, node: id });
  const workspaceHref = href({
    pane: 'run',
    start: id,
    version,
    field: simplifiedWorkspaceArtifactField,
  });
  const manual = flow.allowedSources?.includes('MANUAL') ?? true;
  const secondary = [];
  if (manual && version && flow.supportsWorkspaceInput && !flow.needsWorkspaceInput)
    secondary.push({ label: '从历史目录构建', href: workspaceHref });
  if (
    manual &&
    version &&
    flow.hasRuntimeInputs &&
    !flow.needsArtifactInput &&
    !flow.needsWorkspaceInput
  )
    secondary.push({ label: '带参数运行', href: href({ pane: 'run', start: id, version }) });

  return (
    <li>
      <div className="project-flow-summary">
        <strong>{name}</strong>
        {version ? (
          <a
            className="text-link project-flow-version"
            href={href({ pane: 'published', flow: id, node: id, version })}
          >
            已发布 v{version}
          </a>
        ) : (
          <span className="tag">草稿</span>
        )}
        {latestRun && (
          <a
            className="project-flow-result"
            aria-label={`${name}的最近运行`}
            href={href({ pane: 'history', run: latestRun.id })}
          >
            <Status value={latestRun.status} />
            <span>{formatTime(latestRun.createdAt)}</span>
          </a>
        )}
      </div>
      {canEdit && (
        <div className="workbench-actions project-flow-actions">
          {version && !manual ? (
            <a className="button secondary small" href={href({ pane: 'run', start: id, version })}>
              已禁手动 · 模拟
            </a>
          ) : version && flow.needsArtifactInput ? (
            <a
              className="button primary small"
              href={href({ pane: 'run', start: id, version, field: 'artifactId' })}
            >
              <Play size={15} aria-hidden="true" /> 选择产物
            </a>
          ) : version && flow.needsWorkspaceInput ? (
            <a className="button primary small" href={workspaceHref}>
              <Play size={15} aria-hidden="true" /> 选择历史目录
            </a>
          ) : version ? (
            <button
              type="button"
              className="button primary small"
              disabled={!!busy}
              onClick={() => void start(projectId, flow)}
            >
              <Play size={15} aria-hidden="true" />
              {busy === [projectId, id, version].join('/') ? '正在启动' : '运行'}
            </button>
          ) : null}
          {inDraft && (
            <a
              className="button secondary small"
              href={draftHref}
              aria-label={`编辑执行流「${name}」`}
            >
              <Pencil size={15} aria-hidden="true" /> 编辑
            </a>
          )}
          <ActionMenu label={`${name}的更多操作`} links={secondary} />
        </div>
      )}
    </li>
  );
}

function ProjectCard({
  project,
  entry,
  origin,
  canEdit,
  busy,
  start,
  loading,
  error,
  runError,
}: {
  project: ListedProject;
  entry?: ProjectFlows;
  origin: EntryOrigin;
  canEdit: boolean;
  busy: string;
  start: (projectId: string, flow: Flow) => Promise<void>;
  loading: boolean;
  error: boolean;
  runError?: string;
}) {
  const [expanded, setExpanded] = useState(false);
  const [history, setHistory] = useState(false);
  const hasDelivery = useModule('delivery'),
    monitor = useModule('monitor'),
    logs = useModule('logs'),
    hasFlows = useModule('flows');
  const delivery = hasDelivery && project.workspace?.delivery !== false;
  const detailsId = 'project-details-' + project.id;
  const flows = hasFlows && project.workspace?.flows !== false ? (entry?.flows ?? []) : [];
  const visibleServices = !delivery
    ? []
    : expanded
      ? project.services
      : project.services.slice(0, servicePreviewLimit);
  const standalone = flows.filter((flow) => !flow.serviceIds.length);
  const renderFlows = (items: Flow[]) => (
    <ul className="project-flow-list">
      {items.map((flow) => (
        <ProjectFlowRow
          key={flow.id}
          projectId={project.id}
          flow={flow}
          origin={origin}
          canEdit={canEdit}
          busy={busy}
          start={start}
        />
      ))}
    </ul>
  );
  return (
    <article className="panel project-card">
      <div className="project-card-top">
        <span className="project-avatar" aria-hidden="true">
          <FolderGit2 size={19} />
        </span>
        <div className="project-card-heading">
          <h2>
            <a
              id={'project-title-' + project.id}
              className="text-link"
              href={
                '#' +
                (project.workspace?.flows === false
                  ? projectEntryPath(project.id, 'overview', origin)
                  : projectResourcePath(project.id, origin))
              }
            >
              {project.name}
            </a>
          </h2>
          <div className="project-card-meta">
            {delivery && (
              <button type="button" className="text-button" onClick={() => setHistory(true)}>
                交付历史
              </button>
            )}
            <span className="project-slug mono">{project.slug}</span>
            {entry?.hasDraftChanges && <span className="tag">有未发布修改</span>}
          </div>
        </div>
        {project.services.length > servicePreviewLimit && (
          <button
            type="button"
            className="button secondary small project-details-toggle"
            aria-expanded={expanded}
            aria-controls={detailsId}
            onClick={() => setExpanded(!expanded)}
          >
            {expanded ? (
              <ChevronUp size={15} aria-hidden="true" />
            ) : (
              <ChevronDown size={15} aria-hidden="true" />
            )}
            {expanded ? '收起项目详情' : '展开项目详情'}
          </button>
        )}
      </div>
      {delivery && history && (
        <ProjectHistory id={project.id} name={project.name} onClose={() => setHistory(false)} />
      )}
      {project.tags.length > 0 && (
        <div className="tags">
          {project.tags.map((tag) => (
            <span className="tag" key={tag}>
              {tag}
            </span>
          ))}
        </div>
      )}
      <div id={detailsId} className="project-card-body">
        <ErrorBanner error={runError} />
        {loading && (
          <p className="mini-empty" role="status">
            正在加载执行流…
          </p>
        )}
        {error && <p className="mini-empty">执行流暂不可用</p>}
        {visibleServices.map((service) => {
          const related = flows.filter((flow) => flow.serviceIds.includes(service.id));
          return (
            <section key={service.id} className="project-service-entry" aria-label={service.name}>
              <div className="project-service-identity">
                <h3>
                  <a
                    className="text-link"
                    href={
                      '#' +
                      projectResourcePath(project.id, {
                        ...origin,
                        resource: 'services',
                        serviceId: service.id,
                      })
                    }
                  >
                    {service.name}
                  </a>
                </h3>
                {monitor && logs && (
                  <a
                    className="text-link service-log-link"
                    href={'#' + serviceMonitorLogPath(service.id)}
                  >
                    <ScrollText size={15} aria-hidden="true" /> 查看日志
                  </a>
                )}
                <h4>最近发布</h4>
                {hasFlows &&
                  project.workspace?.flows !== false &&
                  service.flowAttempts?.map((r) => (
                    <a
                      key={r.id}
                      className="text-link"
                      href={
                        '#' +
                        graphWorkbenchPath(project.id, { ...origin, pane: 'history', run: r.id })
                      }
                    >
                      {r.name} · <Status value={r.status} /> ·{' '}
                      {formatTime(r.finishedAt ?? r.startedAt)}
                    </a>
                  ))}
                {service.targets.length ? (
                  <DeliveryStatus targets={service.targets} />
                ) : (
                  !service.flowAttempts?.length && <small>暂无发布记录</small>
                )}
                <h4>当前运行</h4>
                {monitor && service.locations?.length ? (
                  service.locations.map((loc) => (
                    <a
                      key={loc.locationId}
                      className="text-link"
                      href={'#' + serviceMonitorPath(loc.monitorId, loc.locationId)}
                      title={[loc.message, loc.checkedAt && formatTime(loc.checkedAt)]
                        .filter(Boolean)
                        .join(' · ')}
                    >
                      {loc.serverName} · {loc.type === 'DOCKER' ? 'Docker' : 'systemd'} ·{' '}
                      {monitorStatusNames[loc.status]}
                      {loc.stale && '（观测已过期）'}
                    </a>
                  ))
                ) : (
                  <small>未启用监控</small>
                )}
              </div>
              <ProjectAccessLinks
                addresses={service.addresses}
                density="compact"
                showEmpty
                projectId={project.id}
                canEditProbes={canEdit && monitor}
              />
              {project.workspace?.flows !== false && (
                <div className="project-card-flows">
                  <h4>关联执行流</h4>
                  {related.length
                    ? renderFlows(related)
                    : !loading && !error && <span className="mini-empty">暂无关联执行流</span>}
                </div>
              )}
            </section>
          );
        })}
        {!visibleServices.length &&
          (!delivery ? (
            <a className="text-link" href={'#' + projectEntryPath(project.id, 'links', origin)}>
              查看项目资源
            </a>
          ) : (
            <p className="mini-empty">暂无服务</p>
          ))}
        {standalone.length > 0 && (
          <details className="project-unbound-flows">
            <summary>未关联服务的执行流（{standalone.length}）</summary>
            {renderFlows(standalone)}
          </details>
        )}
      </div>
    </article>
  );
}

function Archived({ onClose, restored }: { onClose: () => void; restored: () => Promise<void> }) {
  type Item = { id: string; name: string; archivedAt: number };
  const archive = useResource<Item[]>('/projects/archived');
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  async function restore(item: Item) {
    setBusy(true);
    setError('');
    try {
      await post('/projects/' + item.id + '/restore', { archivedAt: item.archivedAt });
      await restored();
      onClose();
    } catch (e) {
      setError(message(e));
    } finally {
      setBusy(false);
    }
  }
  return (
    <Modal
      title="已归档项目"
      description="恢复后将保留项目原有引用和历史。请核对授权并手动开启需要的触发器。"
      onClose={onClose}
      busy={busy}
    >
      <div className="form-body">
        <ErrorBanner error={error || archive.error} retry={archive.reload} />
        {archive.loading && <Loading />}
        {archive.data?.length === 0 && <p className="mini-empty">暂无归档项目</p>}
        {archive.data?.map((row) => (
          <div key={row.id} className="workspace-row">
            <div>
              <strong>{row.name}</strong>
              <small>{formatTime(row.archivedAt)}</small>
            </div>
            <button
              type="button"
              className="button secondary small"
              disabled={busy}
              onClick={() => void restore(row)}
            >
              恢复项目
            </button>
          </div>
        ))}
      </div>
    </Modal>
  );
}

const projectPageSize = 10;
type ProjectPage = { projects: ListedProject[]; tags: string[]; page: number; total: number };

function projectsPath(params: URLSearchParams, page: number) {
  const next = new URLSearchParams(params);
  if (page > 1) next.set('page', String(page));
  else next.delete('page');
  return '/projects' + (next.size ? '?' + next : '');
}

export function ProjectsPage({ user, search }: { user: User; search?: string }) {
  const filterKey = projectFilterParams(search).toString();
  const origin = workspaceOrigin('projects', filterKey);
  const canEdit = user.role !== 'VIEWER';
  const [busy, setBusy] = useState('');
  const [runError, setRunError] = useState<{ projectId: string; message: string }>();
  const active = useRef(false);
  const requestKeys = useRef(new Map<string, string>());

  async function start(projectId: string, flow: Flow) {
    if (!canEdit || !flow.version || active.current) return;
    active.current = true;
    const sourceRoute = window.location.hash;
    const key = [projectId, flow.id, flow.version].join('/');
    setBusy(key);
    setRunError(undefined);
    const idempotencyKey = requestKeys.current.get(key) ?? graphKey('defaults');
    requestKeys.current.set(key, idempotencyKey);
    const runPath = (field?: string) =>
      graphWorkbenchPath(projectId, {
        ...origin,
        pane: 'run',
        start: flow.id,
        version: flow.version,
        field,
      });
    try {
      const result = await post<
        { outcome: 'STARTED'; runId: string } | { outcome: 'NEEDS_CONFIRMATION' }
      >(
        `/projects/${encodeURIComponent(projectId)}/execution-graph/flows/${encodeURIComponent(flow.id)}/run-defaults`,
        { version: flow.version, idempotencyKey },
      );
      requestKeys.current.delete(key);
      if (window.location.hash !== sourceRoute) return;
      navigate(
        result.outcome === 'STARTED'
          ? graphWorkbenchPath(projectId, { ...origin, pane: 'history', run: result.runId })
          : runPath(),
      );
    } catch (err) {
      if (window.location.hash !== sourceRoute) return;
      const issue = err instanceof ApiError ? err.planIssue : undefined;
      if (
        issue?.code === 'INPUT' ||
        issue?.parameterId === simplifiedWorkspaceArtifactField ||
        (flow.needsArtifactInput && issue?.code === 'RELEASE_TARGET')
      ) {
        const field = issue.parameterId ?? (flow.needsArtifactInput ? 'artifactId' : issue.fieldId);
        requestKeys.current.delete(key);
        navigate(runPath(field));
      } else {
        setRunError({ projectId, message: message(err) });
        if (err instanceof ApiError && err.status === 409) refreshResourceLists('/delivery-flows');
      }
    } finally {
      active.current = false;
      setBusy('');
    }
  }

  return (
    <ProjectCatalogPage
      key={filterKey}
      filterKey={filterKey}
      origin={origin}
      canEdit={canEdit}
      busy={busy}
      start={start}
      runError={runError}
    />
  );
}

function ProjectCatalogPage({
  filterKey,
  origin,
  canEdit,
  busy,
  start,
  runError,
}: {
  filterKey: string;
  origin: EntryOrigin;
  canEdit: boolean;
  busy: string;
  start: (projectId: string, flow: Flow) => Promise<void>;
  runError?: { projectId: string; message: string };
}) {
  const filters = new URLSearchParams(filterKey);
  const requestedPage = Number(filters.get('page') ?? 1);
  filters.delete('page');
  const hasFilters = filters.size > 0;
  const request = new URLSearchParams(filters);
  request.set('page', String(requestedPage));
  request.set('pageSize', String(projectPageSize));
  const projects = useResource<ProjectPage>('/project-catalog?' + request, 15000);
  const list = projects.data?.projects ?? [];
  const page = projects.data?.page ?? requestedPage;
  const [archived, showArchived] = useState(false);
  const modules = useResource<{ enabled: string[] }>('/modules');
  const visibleIds =
    modules.data?.enabled.includes('flows') && page === requestedPage
      ? list
          .filter((p) => p.workspace?.flows !== false)
          .map(({ id }) => id)
          .join(',')
      : '';
  const catalog = useResource<ProjectFlows[]>(
    visibleIds ? '/delivery-flows?' + new URLSearchParams({ projectIds: visibleIds }) : null,
    15000,
  );
  const byProject = new Map((catalog.data ?? []).map((entry) => [entry.projectId, entry]));
  const [query, setQuery] = useState(filters.get('q') ?? '');
  const total = projects.data?.total ?? 0;
  const pages = Math.ceil(total / projectPageSize);
  const canonicalPageLink = projectsPath(filters, page);
  useEffect(() => {
    if (page !== requestedPage) window.location.replace('#' + canonicalPageLink);
  }, [page, requestedPage, canonicalPageLink]);

  function updateFilters(key?: string, value?: string) {
    filters.set('q', query.trim());
    if (key) filters.set(key, value ?? '');
    navigate(projectsPath(projectFilterParams(filters.toString()), 1));
  }
  function clearSearch() {
    setQuery('');
    navigate('/projects');
  }
  function submitSearch(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    updateFilters();
  }

  return (
    <div className="workbench-stack project-release-page">
      <PageHeader
        title="项目发布"
        description=""
        action={
          canEdit && (
            <div className="workbench-actions">
              <button type="button" className="button secondary" onClick={() => showArchived(true)}>
                已归档
              </button>
              <a
                className="button primary"
                href={
                  '#' + projectCreationPath + (origin.originQuery ? '?' + origin.originQuery : '')
                }
              >
                <Plus size={17} aria-hidden="true" /> 新建项目
              </a>
            </div>
          )
        }
      />
      {archived && <Archived onClose={() => showArchived(false)} restored={projects.reload} />}
      <ErrorBanner error={modules.error} retry={modules.reload} />
      <form className="workbench-filterbar project-search" onSubmit={submitSearch}>
        <input
          type="search"
          aria-label="搜索项目"
          maxLength={160}
          value={query}
          onChange={(event) => setQuery(event.target.value)}
          placeholder="项目、服务、访问地址或标签"
        />
        <select
          aria-label="项目标签"
          value={filters.get('tag') ?? ''}
          onChange={(event) => updateFilters('tag', event.target.value)}
        >
          <option value="">全部标签</option>
          {projects.data?.tags.map((tag) => (
            <option key={tag}>{tag}</option>
          ))}
        </select>
        <label className="checkbox-row">
          <input
            type="checkbox"
            checked={filters.has('abnormal')}
            onChange={(event) => updateFilters('abnormal', String(event.target.checked))}
          />
          仅看异常
        </label>
        <div className="workbench-actions">
          <button type="submit" className="button secondary">
            应用筛选
          </button>
          {(hasFilters || query) && (
            <button type="button" className="button secondary" onClick={clearSearch}>
              清除
            </button>
          )}
        </div>
      </form>
      <ErrorBanner error={projects.error} retry={projects.reload} />
      <ErrorBanner
        error={catalog.error && '执行流目录加载失败。' + catalog.error}
        retry={catalog.reload}
      />
      {pages > 1 && (
        <nav className="workbench-actions" aria-label="项目分页">
          <span className="muted" aria-live="polite">
            共 {total} 个项目 · 第 {page} / {pages} 页
          </span>
          <button
            type="button"
            className="button secondary small"
            disabled={page <= 1}
            onClick={() => navigate(projectsPath(filters, page - 1))}
          >
            上一页
          </button>
          <button
            type="button"
            className="button secondary small"
            disabled={page >= pages}
            onClick={() => navigate(projectsPath(filters, page + 1))}
          >
            下一页
          </button>
        </nav>
      )}
      {projects.loading && <Loading />}
      {!projects.loading &&
        projects.data &&
        (list.length === 0 ? (
          <Empty
            icon={<FolderGit2 size={25} />}
            title={hasFilters ? '没有匹配的项目' : '暂无项目'}
            description={
              hasFilters ? '可以更换关键词或清除筛选。' : '创建项目后可配置执行流和服务。'
            }
            action={
              hasFilters && (
                <button type="button" className="button secondary" onClick={clearSearch}>
                  清除搜索
                </button>
              )
            }
          />
        ) : (
          <div className="workbench-stack project-catalog">
            {list.map((project) => {
              const entry = catalog.error ? undefined : byProject.get(project.id);
              return (
                <ProjectCard
                  key={project.id}
                  project={project}
                  entry={entry}
                  origin={origin}
                  canEdit={canEdit}
                  busy={busy}
                  start={start}
                  loading={project.workspace?.flows !== false && !!visibleIds && catalog.loading}
                  error={project.workspace?.flows !== false && Boolean(catalog.error)}
                  runError={runError?.projectId === project.id ? runError.message : undefined}
                />
              );
            })}
          </div>
        ))}
    </div>
  );
}
