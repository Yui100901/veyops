import { useResource } from '../../api';
import type { ProjectDetail, Server } from '../../models';
import {
  collectionLocations,
  runtimeLabels,
  selectorLabels,
  selectorValue,
} from '../service-monitor/monitor-types';
import { serviceMonitorLogPath } from '../service-monitor/service-monitor-route';
import { projectResourcePath } from '../projects/project-workspace-route';
import './graph-service-log-hint.css';

export function GraphServiceLogHint({
  project,
  serviceId,
  servers,
}: {
  project: ProjectDetail;
  serviceId?: string;
  servers?: { data?: Pick<Server, 'id' | 'name'>[] };
}) {
  const service = project.services.find(({ id }) => id === serviceId);
  const locations = collectionLocations(service?.logCollection).filter((loc) => loc.logsEnabled);
  const inventory = useResource<Pick<Server, 'id' | 'name'>[]>(
    locations.length && !servers ? '/servers' : null,
  );
  if (!serviceId) return null;
  if (!service) {
    const archived = project.archivedServices?.find(({ id }) => id === serviceId);
    return (
      <p className="field-note">
        关联服务{archived ? `「${archived.name}」已归档` : '不可用'}，无法读取日志采集配置。
      </p>
    );
  }
  const availableServers = (servers ?? inventory).data;
  const serverNames = new Map(availableServers?.map(({ id, name }) => [id, name]));
  return (
    <aside className="graph-service-log-hint" aria-label="关联服务与日志采集">
      <div className="graph-service-log-heading">
        <strong>
          关联服务 ·{' '}
          <a
            className="text-link"
            href={'#' + projectResourcePath(project.id, { resource: 'services', serviceId })}
            target="_blank"
            rel="noopener noreferrer"
          >
            {service.name}
          </a>
        </strong>
        <span className="tag">
          {locations.length
            ? [...new Set(locations.map((loc) => runtimeLabels[loc.type]))].join(' / ') +
              ' 日志采集'
            : '日志采集未启用'}
        </span>
      </div>
      <p>
        固定运行名 <code>{service.runtimeName}</code>，部署命令可引用{' '}
        <code>$VEYOPS_SERVICE_RUNTIME_NAME</code>。
      </p>
      {locations.length > 0 && (
        <>
          <ul>
            {locations.map((loc) => (
              <li key={JSON.stringify([loc.serverId, loc.type, loc.selector])}>
                {serverNames.get(loc.serverId) ?? '服务器 ' + loc.serverId.slice(0, 8)} ·{' '}
                {runtimeLabels[loc.type]} · {selectorLabels[loc.selector.kind]}{' '}
                <code>{selectorValue(loc.type, loc.selector, service.runtimeName)}</code>
                {loc.type === 'DOCKER' && loc.selector.kind === 'RUNTIME_NAME' && (
                  <>
                    ，匹配同名容器或 <code>io.veyops.service={service.runtimeName}</code> 标签
                  </>
                )}
              </li>
            ))}
          </ul>
          <a className="text-link" href={'#' + serviceMonitorLogPath(service.id)}>
            查看服务日志
          </a>
        </>
      )}
    </aside>
  );
}
