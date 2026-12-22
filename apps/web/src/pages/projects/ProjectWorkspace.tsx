import './project-workspace.css';
import { lazy, Suspense, useEffect, useMemo } from 'react';
import {
  Layers,
  PlayCircle,
  LayoutGrid,
  Link2,
  Workflow,
  Variable,
  Blocks,
  ShieldCheck,
  Activity,
  ArrowLeft,
  Box,
  Boxes,
  Braces,
  FolderGit2,
  GitFork,
  Settings2,
} from 'lucide-react';
import { formatTime, useResource } from '../../api';
import { ErrorBanner, Loading, PageHeader, Status } from '../../components';
import type { ProjectDetail, User } from '../../models';
import { workspaceBackLink } from '../../workspace-navigation';
import type { GraphRunDrafts } from '../execution-graph/run/ExecutionGraphRun';
import { ProjectConfiguration } from './settings/ProjectConfiguration';
import { ProjectDelivery } from './delivery/ProjectDelivery';
import { ProjectResources } from './ProjectResources';
import {
  projectEntries,
  projectEntryPath,
  projectGraphPath,
  readProjectWorkspace,
  type ProjectScope,
} from './project-workspace-route';

const ProjectExecutionGraph = lazy(() => import('../execution-graph/ProjectExecutionGraph'));
const ProjectWorkspacePanels = lazy(() => import('./ProjectWorkspacePanels'));
const icons = {
  scenes: Layers,
  operations: PlayCircle,
  overview: LayoutGrid,
  links: Link2,
  triggers: Workflow,
  variables: Variable,
  environments: Blocks,
  permissions: ShieldCheck,
  monitors: Activity,
  graph: GitFork,
  services: Box,
  artifacts: Boxes,
  repositories: FolderGit2,
  'environment-sets': Braces,
  configuration: Settings2,
};

export function ProjectWorkspace({
  route,
  user,
  onProject,
}: {
  route: NonNullable<ReturnType<typeof readProjectWorkspace>>;
  user: User;
  onProject: (project: ProjectDetail) => void;
}) {
  const { id, entry: requested, location, search, tab } = route;
  const query = new URLSearchParams(search);
  const runId = query.get('run') ?? undefined;
  const graphRunDrafts = useMemo<GraphRunDrafts>(
    () =>
      Object.assign(new Map(), {
        artifactStorageKey: 'veyops:artifact-choice:' + user.id + ':' + id,
      }),
    [user.id, id],
  );
  const summary = useResource<ProjectDetail>('/projects/' + id + '/workspace');
  // Only the pre-workspace migration host lacks both APIs. A denied or
  // archived project on a modular host must keep its normal error state.
  const capabilities = useResource<{ enabled: string[] }>(
    summary.errorStatus === 404 ? '/modules' : null,
  );
  const legacy = summary.errorStatus === 404 && capabilities.errorStatus === 404;
  const ws =
    summary.data?.workspace ??
    (legacy ? { delivery: true, flows: true, monitor: false } : undefined);
  type Entry = keyof typeof projectEntries;
  const visible = (k: Entry) => {
    if (!ws) return false;
    if (legacy)
      return [
        'services',
        'repositories',
        'environment-sets',
        'environments',
        'graph',
        'artifacts',
        'configuration',
      ].includes(k);
    switch (k) {
      case 'artifacts':
      case 'services':
      case 'repositories':
      case 'environment-sets':
      case 'environments':
        return ws.delivery;
      case 'graph':
      case 'triggers':
        return ws.flows;
      case 'monitors':
        return ws.monitor;
      case 'configuration':
        return !summary.data?.archived;
      case 'operations':
        return ws.flows && !summary.data?.archived && user.role !== 'VIEWER';
      case 'scenes':
        return !summary.data?.archived && user.role === 'ADMIN';
      case 'permissions':
        return !summary.data?.archived && user.role !== 'VIEWER';
      default:
        return true;
    }
  };
  const entry = visible(requested) ? requested : legacy ? 'graph' : 'overview';
  const needDelivery = ws?.delivery && ['graph', 'triggers', 'artifacts'].includes(entry);
  const needResources =
    (legacy && entry === 'configuration') ||
    ['services', 'repositories', 'environment-sets', 'environments'].includes(entry);
  const delivery = useResource<ProjectDetail>(
    needDelivery ? '/projects/' + id + '/delivery-context' : null,
  );
  const details = useResource<ProjectDetail>(needResources ? '/projects/' + id : null);
  const projectResource = needDelivery ? delivery : needResources ? details : summary;
  const project = projectResource.data;
  useEffect(() => {
    if (project) onProject(project);
  }, [project, onProject]);
  const back = workspaceBackLink(location);
  const scope = {
    origin: location.origin,
    originQuery: location.originQuery,
    serviceId: location.serviceId,
    environmentId: location.environmentId,
  };
  const title = project?.name || '项目工作台';
  return (
    <div className="project-workspace workbench-stack">
      <header className="project-workspace-header workbench-stack">
        <PageHeader
          eyebrow={project?.slug.toUpperCase() ?? '项目'}
          title={title}
          description={project?.description ?? ''}
          action={
            <a href={'#' + back.path} className="button secondary small project-workspace-back">
              <ArrowLeft size={15} aria-hidden="true" /> 返回{back.label}
            </a>
          }
        />
        <nav
          className="resource-section-switcher workbench-tabs project-entry-nav"
          aria-label="项目工作台"
        >
          {(Object.keys(projectEntries) as (keyof typeof projectEntries)[])
            .filter(visible)
            .map((key) => {
              const Icon = icons[key];
              return (
                <a
                  key={key}
                  aria-current={key === entry ? 'page' : undefined}
                  href={'#' + projectEntryPath(id, key, scope)}
                >
                  <Icon size={16} aria-hidden="true" />
                  {projectEntries[key]}
                </a>
              );
            })}
        </nav>
      </header>
      <ErrorBanner error={projectResource.error} retry={projectResource.reload} />
      {!project ? (
        projectResource.loading && <Loading />
      ) : entry === 'graph' ? (
        <>
          {!runId && !query.has('pane') && !query.has('start') && (
            <ProjectWorkspaceSummary project={project} scope={scope} />
          )}
          <Suspense fallback={<Loading />}>
            <ProjectExecutionGraph
              key={id}
              id={id}
              user={user}
              embedded
              project={project}
              reloadProject={projectResource.reload}
              runDrafts={graphRunDrafts}
              runId={runId}
              search={search}
            />
          </Suspense>
        </>
      ) : entry === 'artifacts' ? (
        <ProjectDelivery
          key={tab + ':' + (search ?? '')}
          id={id}
          user={user}
          embedded
          project={project}
          tab={tab}
          search={search}
        />
      ) : entry === 'configuration' ? (
        <ProjectConfiguration
          project={project}
          user={user}
          onSaved={projectResource.reload}
          backPath={back.path}
        />
      ) : entry === 'operations' ||
        entry === 'scenes' ||
        entry === 'links' ||
        entry === 'overview' ||
        entry === 'variables' ||
        entry === 'permissions' ||
        entry === 'monitors' ||
        entry === 'triggers' ? (
        <Suspense fallback={<Loading />}>
          <ProjectWorkspacePanels
            key={entry}
            entry={entry}
            project={project}
            user={user}
            scope={scope}
            reload={summary.reload}
          />
        </Suspense>
      ) : (
        <ProjectResources
          key={`${location.resource ?? entry}:${search ?? ''}`}
          project={project}
          user={user}
          location={{ ...location, resource: location.resource ?? entry }}
          reload={projectResource.reload}
        />
      )}
    </div>
  );
}

function ProjectWorkspaceSummary({
  project,
  scope,
}: {
  project: ProjectDetail;
  scope: ProjectScope;
}) {
  const runs = useResource<{ id: string; flowName: string; status: string; createdAt: number }[]>(
    project.workspace?.flows === false ? null : `/projects/${project.id}/execution-graph/runs`,
  );
  const latest = runs.data?.[0];
  return (
    <div className="project-workspace-summary">
      <Status value={project.status} />
      {project.workspace?.delivery !== false && (
        <>
          <span>
            服务 <strong>{project.services.length}</strong>
          </span>
          <span>
            仓库 <strong>{project.repositories.length}</strong>
          </span>
          <span>
            变量集合 <strong>{project.environmentSetCount ?? 0}</strong>
          </span>
        </>
      )}
      {project.workspace?.flows !== false && (
        <a
          className="text-link"
          href={'#' + projectGraphPath(project.id, { ...scope, pane: 'history', run: latest?.id })}
        >
          {latest ? `最近运行 · ${latest.flowName} · ${formatTime(latest.createdAt)}` : '运行记录'}
        </a>
      )}
      {latest && <Status value={latest.status} />}
    </div>
  );
}
