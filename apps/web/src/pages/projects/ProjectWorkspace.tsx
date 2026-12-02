import './project-workspace.css';
import { lazy, Suspense, useEffect, useRef } from 'react';
import {
  ArrowLeft,
  Box,
  Boxes,
  Braces,
  FolderGit2,
  GitFork,
  Settings2,
  Sparkles,
} from 'lucide-react';
import { formatTime, useResource } from '../../api';
import { ErrorBanner, Loading, PageHeader, Status } from '../../components';
import type { ProjectDetail, User } from '../../models';
import { workspaceBackLink } from '../../workspace-navigation';
import type { GraphRunDrafts } from '../execution-graph/run/ExecutionGraphRun';
import { ProjectConfiguration } from './settings/ProjectConfiguration';
import { ProjectAIAssistant } from './ProjectAIAssistant';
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
const icons = {
  graph: GitFork,
  services: Box,
  artifacts: Boxes,
  repositories: FolderGit2,
  'environment-sets': Braces,
  ai: Sparkles,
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
  const { id, entry, location, search, tab } = route;
  const query = new URLSearchParams(search);
  const runId = query.get('run') ?? undefined;
  const graphRunDrafts = useRef<GraphRunDrafts>(new Map());
  const projectResource = useResource<ProjectDetail>(
    `/projects/${id}${entry === 'artifacts' || entry === 'graph' ? '/delivery-context' : ''}`,
  );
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
          {(Object.keys(projectEntries) as (keyof typeof projectEntries)[]).map((key) => {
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
              runDrafts={graphRunDrafts.current}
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
      ) : entry === 'ai' ? (
        <ProjectAIAssistant project={project} user={user} scope={scope} />
      ) : entry === 'configuration' ? (
        <ProjectConfiguration
          project={project}
          user={user}
          onSaved={projectResource.reload}
          backPath={back.path}
        />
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
    `/projects/${project.id}/execution-graph/runs`,
  );
  const latest = runs.data?.[0];
  return (
    <div className="project-workspace-summary">
      <Status value={project.status} />
      <span>
        服务 <strong>{project.services.length}</strong>
      </span>
      <span>
        仓库 <strong>{project.repositories.length}</strong>
      </span>
      <span>
        变量集合 <strong>{project.environmentSetCount ?? 0}</strong>
      </span>
      <a
        className="text-link"
        href={'#' + projectGraphPath(project.id, { ...scope, pane: 'history', run: latest?.id })}
      >
        {latest ? `最近运行 · ${latest.flowName} · ${formatTime(latest.createdAt)}` : '运行记录'}
      </a>
      {latest && <Status value={latest.status} />}
    </div>
  );
}
