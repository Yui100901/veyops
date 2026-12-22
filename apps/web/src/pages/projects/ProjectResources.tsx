import { useState } from 'react';
import { Box, FolderGit2, Pencil, Plus, ScrollText } from 'lucide-react';
import { formatTime, message, navigate, remove, useResource } from '../../api';
import { Confirm, DeleteIconButton, ErrorBanner, Loading, Section, Status } from '../../components';
import type { ProjectDetail, Repository, Service, User } from '../../models';
import { RepositoryBinding } from './repositories/RepositoryBinding';
import { ExecutionGraphStartList } from '../execution-graph/run/ExecutionGraphStartStatus';
import { simplifiedModel } from '../execution-graph/simplified-flow';
import { ProjectEnvironment } from './environments/ProjectEnvironment';
import { ProjectEnvironmentSets } from './environments/ProjectEnvironmentSets';
import { ProjectAccessLinks } from './ProjectAccessLinks';
import { AddressProbeDialog } from './AddressProbe';
import { ProjectRepositoryEditor } from './repositories/ProjectRepositoryEditor';
import { ServiceDataProtection } from './protection/ServiceDataProtection';
import { ProjectServiceEditor } from './ProjectServiceEditor';
import { serviceMonitorLogPath } from '../service-monitor/service-monitor-route';
import { ExternalJobs, type ExternalJob } from './ExternalJobs';
import { ProjectServiceCard } from './ProjectServiceCard';
import type { ServiceFlowCatalog } from './ServiceCardFlows';
import { RepositoryDetails } from './repositories/RepositoryBrowser';
import { RepositoryCardRefs } from './repositories/RepositoryCardRefs';
import { ProjectServiceDelivery } from './delivery/ProjectServiceDelivery';
import { ProjectServiceArtifactDefinitions } from './delivery/ProjectServiceArtifactDefinitions';
import { useProjectArtifactDefinitions } from './delivery/ArtifactDefinitionPicker';
import type { GraphDocument, GraphRun } from '../execution-graph/execution-graph-definition';
import { graphResourcePanel, graphStartHref } from '../execution-graph/graph-workbench-context';
import {
  graphResourceReturnHref,
  projectGraphPath,
  projectResourcePath,
  projectResources,
  type GraphResourceReturn,
  type ProjectScope,
  type ResourceLocation as Location,
  type ResourceKind,
} from './project-workspace-route';

const icons = { repositories: FolderGit2, services: Box };
type EditableKind = keyof typeof icons;
type Resource = Repository | Service;
type Props = { project: ProjectDetail; user: User; reload: () => Promise<void> };

function editable(kind: ResourceKind): kind is EditableKind {
  return kind === 'repositories' || kind === 'services';
}

function detail(kind: EditableKind, id: string, origin?: string, originQuery?: string): Location {
  if (kind === 'repositories') return { resource: kind, repositoryId: id, origin, originQuery };
  return { resource: kind, serviceId: id, origin, originQuery };
}

export function ProjectResources({
  project,
  user,
  reload,
  location,
}: Props & { location: Location & { resource: ResourceKind } }) {
  const { id } = project;
  const {
    origin,
    originQuery,
    resource,
    serviceId,
    environmentId,
    repositoryId,
    environmentSetId,
    panel,
    graphPane,
    graphVersion,
    graphNode,
    graphFlow,
    graphStart,
    graphField,
    graphServiceId,
    graphEnvironmentId,
    graphResourcePanel: originalPanel,
  } = location;
  const graphBack = {
    graphPane,
    graphVersion,
    graphNode,
    graphFlow,
    graphStart,
    graphField,
    graphServiceId,
    graphEnvironmentId,
    graphResourcePanel: originalPanel,
  };
  const canEdit = user.role !== 'VIEWER' && !project.archived;
  const kind = editable(resource) ? resource : undefined;
  const ResourceIcon = kind ? icons[kind] : undefined;
  const label = kind ? projectResources[kind] : undefined;
  const [editing, setEditor] = useState<{
    kind: EditableKind;
    item?: Resource;
    focusArtifactAssociations?: boolean;
  }>();
  const [deleting, setDeleting] = useState<{ kind: EditableKind; item: Resource }>();
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  const service =
    resource === 'services' ? project.services.find((row) => row.id === serviceId) : undefined;
  const environment = project.environments.find((row) => row.id === environmentId);
  const repository =
    resource === 'repositories'
      ? project.repositories.find((row) => row.id === repositoryId)
      : undefined;
  const missing =
    (resource === 'services' && serviceId && !service) ||
    (resource === 'environments' && environmentId && !environment) ||
    (resource === 'repositories' && repositoryId && !repository);
  const selected = Boolean(service || (resource === 'environments' && environment) || repository);
  const addingResource = canEdit && kind && !selected && panel === 'new' ? kind : undefined;
  const editor =
    editing ?? (addingResource ? { kind: addingResource, item: undefined } : undefined);
  function closeEditor() {
    setEditor(undefined);
    if (addingResource)
      navigate(projectResourcePath(id, { ...graphBack, origin, originQuery, resource }));
  }
  const showServiceCards =
    !selected && !editor && resource === 'services' && project.services.length > 0;
  const cardRuns = useResource<Record<string, GraphRun>>(
    showServiceCards && project.workspace?.flows !== false
      ? `/projects/${id}/recent-service-graph-runs`
      : null,
  );
  const external = useResource<ExternalJob[]>(
    showServiceCards && project.workspace?.monitor !== false
      ? '/projects/' + id + '/external-jobs'
      : null,
    60000,
  );
  const cardArtifacts = useProjectArtifactDefinitions(id, showServiceCards);
  const cardFlows = useResource<ServiceFlowCatalog[]>(
    showServiceCards && project.workspace?.flows !== false
      ? '/delivery-flows?projectId=' + encodeURIComponent(id)
      : null,
  );
  const resourceHref = (kind: ResourceKind) =>
    '#' + projectResourcePath(id, { ...graphBack, origin, originQuery, resource: kind });
  async function archive() {
    if (!deleting) return;
    setBusy(true);
    setError('');
    try {
      await remove(`/projects/${id}/${deleting.kind}/${deleting.item.id}`);
      const archivedDetail = [service?.id, repository?.id].includes(deleting.item.id);
      if (archivedDetail)
        navigate(
          projectResourcePath(id, { ...graphBack, origin, originQuery, resource: deleting.kind }),
        );
      setDeleting(undefined);
      await reload();
    } catch (err) {
      setError(message(err));
    } finally {
      setBusy(false);
    }
  }
  function itemActions(kind: EditableKind, item: Resource) {
    if (!canEdit) return;
    const label = projectResources[kind];
    return (
      <span className="row-actions">
        <button
          className="button secondary small edit-action"
          type="button"
          aria-label={`编辑${label} ${item.name}`}
          onClick={() => setEditor({ kind, item })}
        >
          <Pencil size={14} /> 编辑
        </button>
        <DeleteIconButton
          label={`移除${label} ${item.name}`}
          onClick={() => {
            setError('');
            setDeleting({ kind, item });
          }}
        />
      </span>
    );
  }
  return (
    <div className="project-resources">
      {graphPane && (
        <a className="back-link" href={graphResourceReturnHref(id, graphBack, origin, originQuery)}>
          {graphPane === 'run' && graphStart ? '← 返回运行参数' : '← 返回执行图'}
        </a>
      )}
      {missing ? (
        <ErrorBanner error="该资源已归档或不属于当前项目。" />
      ) : canEdit && editor ? (
        editor.kind === 'services' ? (
          <ProjectServiceEditor
            key={editor.item?.id ?? 'new-service'}
            projectId={id}
            service={editor.item as Service | undefined}
            focusArtifactAssociations={editor.focusArtifactAssociations}
            onClose={closeEditor}
            onSaved={async (item) => {
              setEditor(undefined);
              await reload();
              if (!editor.item)
                navigate(
                  projectResourcePath(id, {
                    ...detail('services', item.id, origin, originQuery),
                    ...graphBack,
                  }),
                );
            }}
          />
        ) : (
          <ProjectRepositoryEditor
            key={editor.item?.id ?? editor.kind}
            projectId={id}
            role={user.role}
            repository={editor.item as Repository | undefined}
            onAddedMany={async () => {
              closeEditor();
              await reload();
            }}
            onClose={closeEditor}
            onSaved={async (item) => {
              setEditor(undefined);
              await reload();
              if (!editor.item)
                navigate(
                  projectResourcePath(id, {
                    ...detail(editor.kind, item.id, origin, originQuery),
                    ...graphBack,
                  }),
                );
            }}
          />
        )
      ) : (
        <>
          {!selected && kind && ResourceIcon && label && (
            <Section
              key={kind}
              title={label}
              action={
                canEdit && (
                  <button
                    className="button secondary small add-action"
                    type="button"
                    onClick={() => setEditor({ kind })}
                  >
                    <Plus size={14} /> 添加{label}
                  </button>
                )
              }
            >
              {showServiceCards && (
                <>
                  <ErrorBanner error={external.error} retry={external.reload} />
                  <ErrorBanner error={cardRuns.error} retry={cardRuns.reload} />
                  <ErrorBanner error={cardArtifacts.error} retry={cardArtifacts.reload} />
                  <ErrorBanner error={cardFlows.error} retry={cardFlows.reload} />
                </>
              )}
              {project[kind].length ? (
                <div className="resource-list">
                  {project[kind].map((item) => {
                    if ('serviceType' in item)
                      return (
                        <ProjectServiceCard
                          key={item.id}
                          projectId={id}
                          service={item}
                          scope={{ origin, originQuery }}
                          graphBack={graphBack}
                          actions={itemActions('services', item)}
                          canEdit={canEdit}
                          jobs={external.data?.filter((j) => j.serviceId === item.id)}
                          definitions={cardArtifacts.data}
                          artifactError={cardArtifacts.error}
                          catalog={cardFlows.data}
                          flowError={cardFlows.error}
                          latest={cardRuns.data?.[item.id]}
                        />
                      );
                    return (
                      <div key={item.id} className="project-repository-card">
                        <span className="resource-avatar">
                          <ResourceIcon size={17} />
                        </span>
                        <div>
                          <a
                            className="text-link"
                            href={
                              '#' +
                              projectResourcePath(id, {
                                ...detail(kind, item.id, origin, originQuery),
                                ...graphBack,
                              })
                            }
                          >
                            {item.name}
                          </a>
                          <small>{item.cloneUrl}</small>
                          {item.sourceNotice && <small>{item.sourceNotice}</small>}
                        </div>
                        {itemActions(kind, item)}
                        <RepositoryCardRefs
                          projectId={id}
                          repository={item}
                          canSync={canEdit}
                          reload={reload}
                        />
                      </div>
                    );
                  })}
                </div>
              ) : (
                <p className="mini-empty">尚未添加{label}</p>
              )}
            </Section>
          )}
          {service && (
            <ServiceDetails
              project={project}
              reload={reload}
              user={user}
              service={service}
              origin={origin}
              originQuery={originQuery}
              panel={panel}
              probe={location.probe}
              graphBack={graphBack}
              preferredEnvironmentId={environment?.id}
              actions={itemActions('services', service)}
              editArtifactAssociations={
                canEdit
                  ? () =>
                      setEditor({
                        kind: 'services',
                        item: service,
                        focusArtifactAssociations: true,
                      })
                  : undefined
              }
            />
          )}
          {resource === 'environments' && environment && (
            <ProjectEnvironment
              project={project}
              user={user}
              environment={environment}
              panel={panel}
              origin={origin}
              originQuery={originQuery}
              graphBack={graphBack}
            />
          )}
          {resource === 'environments' && !environment && (
            <Section title="历史环境" subtitle="项目环境配置保留供历史记录查阅。">
              {project.environments.length ? (
                <ul>
                  {project.environments.map((entry) => (
                    <li key={entry.id}>
                      <a
                        className="text-link"
                        href={
                          '#' +
                          projectResourcePath(id, {
                            ...graphBack,
                            origin,
                            originQuery,
                            resource,
                            environmentId: entry.id,
                          })
                        }
                      >
                        {entry.name}
                      </a>
                    </li>
                  ))}
                </ul>
              ) : (
                <p className="muted">没有历史环境记录。</p>
              )}
              <a className="button secondary small" href={resourceHref('environment-sets')}>
                查看变量集合
              </a>
            </Section>
          )}
          {repository && (
            <RepositoryDetails
              projectId={id}
              user={user}
              repository={repository}
              origin={origin}
              originQuery={originQuery}
              panel={panel}
              graphBack={graphBack}
              onSynced={reload}
              onClose={() =>
                navigate(
                  projectResourcePath(id, {
                    ...graphBack,
                    origin,
                    originQuery,
                    resource: 'repositories',
                  }),
                )
              }
              actions={itemActions('repositories', repository)}
            />
          )}
          {resource === 'environment-sets' && (
            <ProjectEnvironmentSets
              projectId={id}
              projectArchived={project.archived}
              user={user}
              environmentSetId={environmentSetId}
              origin={origin}
              originQuery={originQuery}
              graphBack={graphBack}
            />
          )}
        </>
      )}
      {deleting && (
        <Confirm
          title={`移除${projectResources[deleting.kind]}`}
          description={`归档「${deleting.item.name}」。配置、可运行图版本或在途任务仍引用它时会阻止归档。`}
          label="移除"
          destructive
          busy={busy}
          error={error}
          onClose={() => !busy && setDeleting(undefined)}
          onConfirm={archive}
        />
      )}
    </div>
  );
}

function ServiceDetails({
  project,
  reload,
  user,
  service,
  origin,
  originQuery,
  panel,
  probe,
  actions,
  editArtifactAssociations,
  preferredEnvironmentId,
  graphBack,
}: Props & {
  service: Service;
  origin?: string;
  originQuery?: string;
  panel?: string;
  probe?: string;
  actions: React.ReactNode;
  editArtifactAssociations?: () => void;
  preferredEnvironmentId?: string;
  graphBack: GraphResourceReturn;
}) {
  const { id } = project;
  const serviceId = service.id;
  const scope: ProjectScope = { serviceId, origin, originQuery };
  const graphScope = { ...scope, resourcePanel: graphResourcePanel(panel) };
  const path = (subpanel?: string) =>
    projectResourcePath(id, {
      ...graphBack,
      origin,
      originQuery,
      resource: 'services',
      serviceId,
      panel: subpanel,
    });
  const protecting = panel === 'data-protection' || panel === 'external-jobs';
  const graph = useResource<GraphDocument>(
    protecting || project.workspace?.flows === false ? null : `/projects/${id}/execution-graph`,
  );
  const version = graph.data?.publishedVersion;
  const published = useResource<{ version: number; definition: GraphDocument['draft'] }>(
    !protecting && version ? `/projects/${id}/execution-graph/versions/${version}` : null,
  );
  const activePublished = published.data?.version === version ? published.data : undefined;
  const repos = useResource<{ repositoryId: string; repoPath: string; isPrimary: boolean }[]>(
    protecting ? null : `/services/${serviceId}/repositories`,
  );
  const recentRuns = useResource<GraphRun[]>(
    protecting || project.workspace?.flows === false
      ? null
      : `/projects/${id}/services/${serviceId}/recent-graph-runs`,
  );
  const graphError = graph.error || published.error;
  const canEditProbes = user.role !== 'VIEWER' && !project.archived;
  const linkedAddress = probe && service.addresses.find((address) => address.id === probe);
  if (panel === 'external-jobs')
    return (
      <ExternalJobs
        key={serviceId}
        projectId={id}
        serviceId={serviceId}
        canEdit={canEditProbes}
        back={'#' + path()}
      />
    );
  if (protecting)
    return (
      <ServiceDataProtection
        key={serviceId}
        projectId={id}
        service={service}
        user={user}
        archived={project.archived}
        returnHref={'#' + path()}
      />
    );
  return (
    <>
      <Section
        title={service.name}
        subtitle={service.description || service.slug}
        action={
          <div className="workbench-actions">
            <a className="button secondary small" href={'#' + path('external-jobs')}>
              外部定时作业
            </a>
            <a className="button secondary small" href={'#' + path('data-protection')}>
              数据保护
            </a>
            <a className="button secondary small" href={'#' + serviceMonitorLogPath(serviceId)}>
              <ScrollText size={15} /> 查看日志
            </a>
            {actions}
          </div>
        }
        className="project-service-detail"
        body="compact"
      >
        <ProjectAccessLinks
          addresses={service.addresses ?? []}
          showEmpty
          projectId={id}
          canEditProbes={canEditProbes}
        />
        {linkedAddress ? (
          <AddressProbeDialog
            key={linkedAddress.id}
            addressId={linkedAddress.id}
            name={linkedAddress.name}
            projectId={id}
            canEdit={canEditProbes}
            onClose={() => navigate(path(panel))}
          />
        ) : probe ? (
          <p className="field-note">此服务已不包含通知中的访问地址。</p>
        ) : null}
      </Section>
      <ProjectServiceArtifactDefinitions
        projectId={id}
        serviceId={serviceId}
        onEdit={editArtifactAssociations}
        scope={scope}
      />
      <Section
        title="已发布执行流"
        body="regular"
        action={
          <div className="heading-actions">
            {canEditProbes && (
              <a
                className="button secondary small"
                href={'#' + projectGraphPath(id, { ...scope, pane: 'draft', quick: 'deploy' })}
              >
                快速创建部署草稿
              </a>
            )}
            <a className="text-link" href={'#' + projectGraphPath(id, scope)}>
              查看执行图 →
            </a>
          </div>
        }
      >
        {graphError ? (
          <ErrorBanner error={graphError} retry={graph.error ? graph.reload : published.reload} />
        ) : graph.loading || (version && !activePublished) ? (
          <Loading />
        ) : activePublished?.definition.canvas?.model === simplifiedModel ? (
          <ExecutionGraphStartList
            project={project}
            scope={graphScope}
            flows={activePublished.definition.flows}
            version={activePublished.version}
            canRepair={user.role !== 'VIEWER' && !project.archived}
            href={(flow) => graphStartHref(id, flow.id, graphScope)}
          />
        ) : activePublished ? (
          <p className="mini-empty">当前发布版供历史查阅。发布简化执行图后可从此处运行。</p>
        ) : (
          <p className="mini-empty">项目尚未发布执行图。</p>
        )}
      </Section>
      {panel === 'repositories' && user.role !== 'VIEWER' && !project.archived ? (
        <RepositoryBinding
          project={project}
          reloadProject={reload}
          serviceId={serviceId}
          onClose={() => navigate(path())}
        />
      ) : (
        <Section
          title="关联仓库"
          action={
            user.role !== 'VIEWER' &&
            !project.archived && (
              <a className="button secondary small" href={'#' + path('repositories')}>
                设置仓库关联
              </a>
            )
          }
        >
          <ErrorBanner error={repos.error} retry={repos.reload} />
          {repos.loading ? (
            <Loading />
          ) : repos.data?.length ? (
            <div className="project-resource-links">
              {repos.data.map((link) => (
                <a
                  className="button secondary small"
                  key={link.repositoryId}
                  href={
                    '#' +
                    projectResourcePath(
                      id,
                      detail('repositories', link.repositoryId, origin, originQuery),
                    )
                  }
                >
                  {project.repositories.find(({ id }) => id === link.repositoryId)?.name ||
                    link.repositoryId}
                  {link.isPrimary && <span className="tag">主仓库</span>}
                  <code>{link.repoPath}</code>
                </a>
              ))}
            </div>
          ) : (
            <p className="mini-empty">这个服务尚未关联仓库。</p>
          )}
        </Section>
      )}
      <Section
        title="最近执行流运行"
        action={
          <a className="text-link" href={'#' + projectGraphPath(id, { ...scope, pane: 'history' })}>
            查看项目运行记录 →
          </a>
        }
      >
        <ErrorBanner error={recentRuns.error} retry={recentRuns.reload} />
        {recentRuns.loading ? (
          <Loading />
        ) : recentRuns.data?.length ? (
          <ul className="graph-edge-list">
            {recentRuns.data.map((run) => (
              <li key={run.id}>
                <div className="heading-actions">
                  <a
                    className="text-link"
                    href={'#' + projectGraphPath(id, { ...scope, pane: 'history', run: run.id })}
                  >
                    {run.flowName}
                  </a>
                  <Status value={run.status} />
                  <small>
                    v{run.version} · {formatTime(run.createdAt)}
                  </small>
                </div>
              </li>
            ))}
          </ul>
        ) : !recentRuns.error ? (
          <p className="mini-empty">这个服务还没有执行流运行记录。</p>
        ) : null}
      </Section>
      <ProjectServiceDelivery
        key={serviceId}
        projectId={id}
        serviceId={serviceId}
        preferredEnvironmentId={preferredEnvironmentId}
        canCheck={project.archived ? undefined : user.role !== 'VIEWER'}
      />
    </>
  );
}
