import type { ReactNode } from 'react';
import {JobSummary,type ExternalJob} from './ExternalJobs';
import { Box, ScrollText } from 'lucide-react';
import { formatTime } from '../../api';
import { serviceMonitorLogPath } from '../service-monitor/service-monitor-route';
import { collectionLocations, runtimeLabels } from '../service-monitor/monitor-types';
import { Status } from '../../components';
import { serviceTypeNames, type Service } from '../../models';
import type { GraphRun } from '../execution-graph/execution-graph-definition';
import { ProjectAccessLinks } from './ProjectAccessLinks';
import { ServiceCardFlows, type ServiceFlowCatalog } from './ServiceCardFlows';
import type { ArtifactDefinition } from './delivery/ArtifactDefinitionPicker';
import { ServiceArtifactLinks } from './delivery/ProjectServiceArtifactDefinitions';
import {
  projectGraphPath,
  projectResourcePath,
  type ProjectScope,
  type GraphResourceReturn,
} from './project-workspace-route';

export function ProjectServiceCard({
  projectId,
  service,
  scope,
  graphBack,
  actions,
  canEdit,
  definitions,
  artifactError,
  catalog,
  flowError,
  jobs,latest,
}: {
  projectId: string;
  service: Service;
  scope: ProjectScope;
  graphBack: GraphResourceReturn;
  actions: ReactNode;
  canEdit: boolean;
  definitions?: ArtifactDefinition[];
  artifactError?: string;
  catalog?: ServiceFlowCatalog[];
  flowError?: string;
  jobs?:ExternalJob[];latest?: GraphRun;
}) {
  const location = { ...graphBack, ...scope, resource: 'services' as const, serviceId: service.id };
  const logs = collectionLocations(service.logCollection).filter(loc => loc.logsEnabled);
  return (
    <article className="project-service-card" aria-label={service.name}>
      <header className="project-service-card-header">
        <span className="resource-avatar">
          <Box size={17} aria-hidden="true" />
        </span>
        <div className="project-service-card-name">
          <h3>
            <a className="text-link" href={'#' + projectResourcePath(projectId, location)}>
              {service.name}
            </a>
          </h3>
          <code>{service.slug}</code>
        </div>
        <div className="project-service-card-actions">
          <a
            className="button secondary small"
            href={'#' + serviceMonitorLogPath(service.id)}
          >
            <ScrollText size={15} aria-hidden="true" /> 查看日志
          </a>
          {actions}
        </div>
      </header>
      <div className="project-service-card-columns">
        <ProjectAccessLinks addresses={service.addresses ?? []} showEmpty projectId={projectId} canEditProbes={canEdit} />
        <ServiceCardFlows
          projectId={projectId}
          serviceId={service.id}
          scope={scope}
          catalog={catalog}
          error={flowError}
          showDrafts={canEdit}
        />
        <div className="project-service-card-artifacts">
          <h4>关联产物</h4>
          {definitions ? (
            <ServiceArtifactLinks definitions={definitions} serviceId={service.id} scope={scope} />
          ) : (
            <p className="field-note">{artifactError ? '关联产物暂不可用' : '正在加载关联产物…'}</p>
          )}
        </div>
      </div>
      {jobs&&jobs.length>0&&<section><a className="text-link" href={'#'+projectResourcePath(projectId,{...location,panel:'external-jobs'})}>外部定时作业</a>{jobs.map(j=><JobSummary key={j.id} j={j}/>)}</section>}
      <footer className="project-service-card-footer">
        <span className="tag">{serviceTypeNames[service.serviceType] ?? service.serviceType}</span>
        <span>
          {logs.length
            ? [...new Set(logs.map(loc => runtimeLabels[loc.type]))].join(' / ') +
              ' 日志 · ' +
              logs.length +
              ' 个部署位置'
            : '日志采集未启用'}
        </span>
        {latest && (
          <div className="project-service-last-run">
            <a
              className="text-link"
              href={
                '#' +
                projectGraphPath(projectId, {
                  ...scope,
                  serviceId: service.id,
                  pane: 'history',
                  run: latest.id,
                })
              }
            >
              最近运行 · {latest.flowName}
            </a>
            <Status value={latest.status} />
            <time dateTime={new Date(latest.createdAt).toISOString()}>
              {formatTime(latest.createdAt)}
            </time>
          </div>
        )}
      </footer>
    </article>
  );
}
