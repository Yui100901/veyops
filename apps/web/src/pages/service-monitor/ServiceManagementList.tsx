import { useModule } from '../../modules';
import { useEffect, useState } from 'react';
import { Pencil, Plus, ScrollText } from 'lucide-react';
import { navigate, useResource } from '../../api';
import { ErrorBanner, Field, Loading, PageHeader, RefreshButton, Section } from '../../components';
import type { Project } from '../../models';
import { ServerSelect, useBatchTargetResources } from '../operations/CompactTargetPicker';
import { monitorStatusNames, monitorStatusTone, type MonitorStatus } from './monitor-activity';
import {
  runtimeLabels,
  selectorValue,
  type RuntimeType,
  type ServiceMonitorRecord,
} from './monitor-types';
import {
  serviceMonitorPath,
  serviceInstancesPath,
  serviceMonitorLogPath,
  monitorEventPath,
} from './service-monitor-route';
import { RuntimeServiceList } from './RuntimeServiceList';

export interface ServiceFilters {
  instanceId?: string;
  q: string;
  type: RuntimeType | '';
  status: string;
  monitoring: string;
  projectId: string;
}

function registeredMatches(s: ServiceMonitorRecord, filters: ServiceFilters) {
  if (filters.projectId && s.projectId !== filters.projectId) return false;
  const needle = filters.q.trim().toLocaleLowerCase();
  const serviceMatches = [s.name, s.runtimeName, s.projectName, s.serviceName].some((value) =>
    value?.toLocaleLowerCase().includes(needle),
  );
  if (!s.locations.length) {
    return serviceMatches && !filters.type && !filters.status && filters.monitoring !== 'on';
  }
  return s.locations.some((loc) => {
    if (filters.type && loc.type !== filters.type) return false;
    if (filters.monitoring && loc.monitorEnabled !== (filters.monitoring === 'on')) return false;
    if (
      filters.status &&
      (!loc.monitorEnabled || (loc.observation?.status ?? 'PENDING') !== filters.status)
    )
      return false;
    return (
      serviceMatches ||
      [
        loc.serverName,
        runtimeLabels[loc.type],
        selectorValue(loc.type, loc.selector, s.runtimeName),
        ...(loc.observation?.instances.map((i) => i.name) ?? []),
      ].some((value) => value.toLocaleLowerCase().includes(needle))
    );
  });
}

function RegisteredServices({ filters, canEdit }: { filters: ServiceFilters; canEdit: boolean }) {
  const withLogs = useModule('logs');
  const list = useResource<{ items: ServiceMonitorRecord[] }>('/service-monitors', 15000);
  const rows = (list.data?.items ?? []).filter((s) => registeredMatches(s, filters));
  return (
    <Section
      title="已登记服务"
      subtitle={list.data && '共 ' + rows.length + ' 个服务'}
      action={<RefreshButton onClick={list.reload} />}
    >
      <ErrorBanner error={list.error} retry={list.reload} />
      {list.loading ? (
        <Loading />
      ) : (
        list.data &&
        (!rows.length ? (
          <p className="mini-empty">
            {list.data.items.length
              ? '没有符合筛选条件的服务'
              : '暂无已登记服务，选择服务器可查看其服务清单。'}
          </p>
        ) : (
          <ul className="monitor-list">
            {rows.map((s) => {
              const statuses = new Map<MonitorStatus, number>();
              for (const loc of s.locations.filter((l) => l.monitorEnabled)) {
                const status = loc.observation?.status ?? 'PENDING';
                statuses.set(status, (statuses.get(status) ?? 0) + 1);
              }
              const servers = [...new Set(s.locations.map((loc) => loc.serverName))].join('、');
              const types = [...new Set(s.locations.map((loc) => runtimeLabels[loc.type]))].join(
                ' / ',
              );
              return (
                <li key={s.id}>
                  <div className="monitor-list-title">
                    <a className="text-link" href={'#' + serviceMonitorPath(s.id)}>
                      {s.name}
                    </a>
                    {s.projectName && <small title={s.projectName}>项目 · {s.projectName}</small>}
                  </div>
                  <div className="monitor-target-summary">
                    <span>{types || '暂无部署位置'}</span>
                    {servers && <small title={servers}>{servers}</small>}
                  </div>
                  <div className="monitor-statuses">
                    {statuses.size ? (
                      [...statuses].map(([status, count]) => (
                        <span key={status} className={'status ' + monitorStatusTone(status)}>
                          {monitorStatusNames[status]} {count}
                        </span>
                      ))
                    ) : (
                      <small>未启用监控</small>
                    )}
                  </div>
                  <div className="workbench-actions">
                    <a className="button secondary small" href={'#' + serviceInstancesPath(s.id)}>
                      实例管理
                    </a>
                    {withLogs && (
                      <a
                        className="button secondary small"
                        href={'#' + serviceMonitorLogPath(s.id)}
                      >
                        <ScrollText size={15} />
                        查看日志
                      </a>
                    )}
                    {canEdit && (
                      <a
                        className="button secondary small edit-action"
                        href={'#' + serviceMonitorPath(s.id) + '/edit'}
                      >
                        <Pencil size={15} />
                        设置监控
                      </a>
                    )}
                  </div>
                </li>
              );
            })}
          </ul>
        ))
      )}
    </Section>
  );
}

export function ServiceManagementList({
  canEdit,
  params,
}: {
  canEdit: boolean;
  params: URLSearchParams;
}) {
  const { servers, groups } = useBatchTargetResources();
  const linked = useModule('delivery');
  const projects = useResource<Project[]>(linked ? '/projects' : null);
  const serverId = params.get('serverId') || '';
  const sourceEvent = params.get('eventId');
  const origin = useResource<{ id: string; monitorId: string; locationId: string }>(
    sourceEvent ? '/service-monitor-events/' + encodeURIComponent(sourceEvent) + '/context' : null,
  );
  const type = params.get('type');
  const initialQuery = params.get('q') || '';
  const [q, setQ] = useState(initialQuery);
  useEffect(() => setQ(initialQuery), [initialQuery]);
  const filters: ServiceFilters = {
    instanceId: params.get('instanceId') || undefined,
    q,
    type: type === 'DOCKER' || type === 'SYSTEMD' ? type : '',
    status: params.get('status') || '',
    monitoring: params.get('monitoring') || '',
    projectId: linked ? params.get('projectId') || '' : '',
  };
  function select(key: string, value: string) {
    const next = new URLSearchParams(params);
    next.delete('instanceId');
    if (q) next.set('q', q);
    else next.delete('q');
    if (value) next.set(key, value);
    else next.delete(key);
    if (
      key === 'serverId' &&
      value &&
      ['MISSING', 'PENDING', 'UNREACHABLE'].includes(filters.status)
    )
      next.delete('status');
    navigate(serviceMonitorPath() + (next.size ? '?' + next : ''));
  }
  return (
    <div className="workbench-stack monitor-workspace">
      {origin.data && (
        <a className="back-link" href={'#' + monitorEventPath(origin.data)}>
          返回告警位置
        </a>
      )}
      <PageHeader
        title="服务管理"
        description=""
        action={
          canEdit && (
            <a
              className="button primary"
              href={
                '#' +
                serviceMonitorPath() +
                '/new' +
                (serverId
                  ? '?' +
                    new URLSearchParams({ serverId, ...(filters.type && { type: filters.type }) })
                  : '')
              }
            >
              <Plus size={16} />
              接入服务
            </a>
          )
        }
      />
      <div className="monitor-filters">
        <Field label="服务器">
          <ServerSelect
            servers={servers.data ?? []}
            groups={groups.data ?? []}
            value={serverId}
            emptyText="全部已登记服务"
            onChange={(e) => select('serverId', e.target.value)}
          />
        </Field>
        <Field label="服务类型">
          <select value={filters.type} onChange={(e) => select('type', e.target.value)}>
            <option value="">全部类型</option>
            <option value="DOCKER">Docker 容器</option>
            <option value="SYSTEMD">systemd 服务</option>
          </select>
        </Field>
        <Field label="运行状态">
          <select value={filters.status} onChange={(e) => select('status', e.target.value)}>
            <option value="">全部状态</option>
            {Object.entries(monitorStatusNames)
              .filter(
                ([value]) => !serverId || !['MISSING', 'PENDING', 'UNREACHABLE'].includes(value),
              )
              .map(([value, label]) => (
                <option key={value} value={value}>
                  {label}
                </option>
              ))}
          </select>
        </Field>
        <Field label="状态监控">
          <select value={filters.monitoring} onChange={(e) => select('monitoring', e.target.value)}>
            <option value="">全部</option>
            <option value="on">已启用</option>
            <option value="off">未启用</option>
          </select>
        </Field>
        {linked && (
          <Field label="关联项目">
            <select value={filters.projectId} onChange={(e) => select('projectId', e.target.value)}>
              <option value="">全部项目</option>
              {projects.data?.map((p) => (
                <option key={p.id} value={p.id}>
                  {p.name}
                </option>
              ))}
            </select>
          </Field>
        )}
        <Field label="关键词">
          <input
            type="search"
            value={q}
            onChange={(e) => setQ(e.target.value)}
            onKeyDown={(e) => {
              if (e.key === 'Enter' && !e.nativeEvent.isComposing) select('q', q);
            }}
            placeholder={
              !linked
                ? '服务、运行名或主机'
                : serverId
                  ? '名称、镜像、项目或服务'
                  : '服务、运行名、项目或服务器'
            }
          />
        </Field>
      </div>
      <ErrorBanner
        error={servers.error || groups.error || projects.error}
        retry={servers.error ? servers.reload : groups.error ? groups.reload : projects.reload}
      />
      {serverId ? (
        <RuntimeServiceList
          key={serverId + '/' + filters.type}
          serverId={serverId}
          serverName={servers.data?.find((s) => s.id === serverId)?.name || ''}
          filters={filters}
          canEdit={canEdit}
        />
      ) : (
        <RegisteredServices filters={filters} canEdit={canEdit} />
      )}
    </div>
  );
}
