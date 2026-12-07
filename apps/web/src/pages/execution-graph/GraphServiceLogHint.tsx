import { useResource } from '../../api';
import type { ProjectDetail, Server } from '../../models';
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
  const config = service?.logCollection;
  const inventory = useResource<Pick<Server, 'id' | 'name'>[]>(
    config?.enabled && !servers ? '/servers' : null,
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
          {config?.enabled
            ? config.mode === 'DOCKER'
              ? 'Docker 日志采集'
              : 'systemd 日志采集'
            : '日志采集未启用'}
        </span>
      </div>
      <p>
        固定运行名 <code>{service.runtimeName}</code>，部署命令可引用{' '}
        <code>$VEYOPS_SERVICE_RUNTIME_NAME</code>。
      </p>
      {config?.enabled && (
        <>
          <p>
            {config.mode === 'DOCKER' ? (
              <>
                采集同名容器，或带有 <code>io.veyops.service={service.runtimeName}</code>{' '}
                标签的所有容器的标准输出和标准错误。
              </>
            ) : (
              <>
                采集 <code>{service.runtimeName}.service</code> 单元的 journal 日志。
              </>
            )}
          </p>
          <p>
            采集服务器 ·{' '}
            {availableServers
              ? config.serverIds
                  .map((id) => serverNames.get(id) ?? `未知服务器（${id.slice(0, 8)}）`)
                  .join('、') || '尚未配置'
              : `${config.serverIds.length} 台`}
          </p>
        </>
      )}
    </aside>
  );
}
