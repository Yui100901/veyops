import { useModule } from '../../modules';
import { useState } from 'react';
import { Activity, ArrowLeft, Pencil, RefreshCw, ScrollText } from 'lucide-react';
import { formatTime, message, navigate, post, remove, useResource } from '../../api';
import {
  Confirm,
  DeleteIconButton,
  ErrorBanner,
  Loading,
  PageHeader,
  Section,
} from '../../components';
import type { User } from '../../models';
import { projectResourcePath } from '../projects/project-workspace-route';
import {
  monitorEventNames,
  monitorStatusNames,
  monitorStatusTone,
  type MonitorEvent,
  type MonitorStatus,
} from './monitor-activity';
import { ServiceManagementList } from './ServiceManagementList';
import { MonitorEditor } from './MonitorEditor';
import { RegisteredInstances } from './RegisteredInstances';
import { MonitorLogs } from './MonitorLogs';
import { DiscoveryIssues, MonitorEventDetail } from './MonitorEventDetail';
import {
  runtimeLabels,
  selectorLabels,
  selectorValue,
  type MonitorLocation,
  type ServiceMonitorRecord,
} from './monitor-types';
import {
  serviceMonitorLogPath,
  serviceInstancesPath,
  monitorEventPath,
  serviceMonitorPath,
  serverServiceManagementPath,
} from './service-monitor-route';
import './service-monitor.css';

function State({ status, count }: { status: MonitorStatus; count?: number }) {
  return (
    <span className={'status ' + monitorStatusTone(status)}>
      {monitorStatusNames[status]}
      {count !== undefined && ' ' + count}
    </span>
  );
}
function LocationState({
  location: loc,
  monitor,
}: {
  location: MonitorLocation;
  monitor: ServiceMonitorRecord;
}) {
  const withLogs = useModule('logs');
  const observation = loc.observation;
  return (
    <li className="monitor-deployment">
      <div className="monitor-deployment-header">
        <h3>
          <a className="text-link" href={'#' + serverServiceManagementPath(loc.serverId, loc.type)}>
            {loc.serverName}
          </a>
        </h3>
        <span className="tag">{runtimeLabels[loc.type]}</span>
        {loc.monitorEnabled ? (
          <State status={observation?.status ?? 'PENDING'} />
        ) : (
          <span>状态监控已停用</span>
        )}
        <a className="text-link" href={'#' + serviceInstancesPath(monitor.id, loc.id)}>
          实例管理
        </a>
        {withLogs && loc.logsEnabled && (
          <a className="text-link" href={'#' + serviceMonitorLogPath(monitor.id, loc.id)}>
            查看此位置日志
          </a>
        )}
      </div>
      <div className="monitor-location-meta">
        <span>
          {selectorLabels[loc.selector.kind]} ·{' '}
          <code>{selectorValue(loc.type, loc.selector, monitor.runtimeName)}</code>
        </span>
        {withLogs && <span>{loc.logsEnabled ? '采集日志' : '日志已停用'}</span>}
        <span>{loc.alertsEnabled ? '告警已开启' : '告警已关闭'}</span>
        {Boolean(observation?.checkedAt) && (
          <time>最近检查 {formatTime(observation?.checkedAt)}</time>
        )}
      </div>
      {loc.monitorEnabled && observation?.message && <p>{observation.message}</p>}
      {loc.monitorEnabled && Boolean(observation?.instances.length) && (
        <ul className="monitor-instances">
          {observation?.instances.map((item) => (
            <li key={item.id}>
              <code>{item.name || item.id}</code>
              <span>{monitorStatusNames[item.state]}</span>
              {item.restarts != null && <span>重启 {item.restarts} 次</span>}
              {item.startedAt && (
                <span>
                  启动于{' '}
                  {Number.isNaN(Date.parse(item.startedAt))
                    ? item.startedAt
                    : formatTime(Date.parse(item.startedAt))}
                </span>
              )}
            </li>
          ))}
        </ul>
      )}
    </li>
  );
}
function MonitorDetail({
  monitor,
  query,
  canEdit,
  reload,
}: {
  monitor: ServiceMonitorRecord;
  query: URLSearchParams;
  canEdit: boolean;
  reload: () => Promise<void>;
}) {
  const withLogs = useModule('logs');
  const logs = withLogs && query.get('panel') === 'logs';
  const instances = query.get('panel') === 'instances';
  const overview = !logs && !instances;
  const id = monitor.id,
    selected = query.get('locationId') ?? '';
  const eventId = query.get('eventId') ?? '';
  const [cursors, setCursors] = useState<string[]>([]);
  const eventQuery = new URLSearchParams();
  if (selected) eventQuery.set('locationId', selected);
  if (eventId) eventQuery.set('eventId', eventId);
  const cursor = cursors.at(-1);
  if (cursor) eventQuery.set('cursor', cursor);
  const events = useResource<{ items: MonitorEvent[]; nextCursor: string | null }>(
    overview ? '/service-monitors/' + encodeURIComponent(id) + '/events?' + eventQuery : null,
    cursor ? 0 : 15000,
  );
  const [busy, setBusy] = useState(false),
    [error, setError] = useState(''),
    [deleting, setDeleting] = useState(false);
  const locations = monitor.locations.filter((loc) => !selected || loc.id === selected);
  async function refresh() {
    if (busy) return;
    setBusy(true);
    setError('');
    try {
      await post(
        '/service-monitors/' +
          encodeURIComponent(id) +
          '/refresh' +
          (selected ? '?' + new URLSearchParams({ locationId: selected }) : ''),
      );
      await Promise.all([reload(), events.reload()]);
    } catch (cause) {
      setError(message(cause));
    } finally {
      setBusy(false);
    }
  }
  async function discard() {
    if (busy) return;
    setBusy(true);
    setError('');
    try {
      await remove('/service-monitors/' + encodeURIComponent(id));
      navigate(serviceMonitorPath());
    } catch (cause) {
      setError(message(cause));
    } finally {
      setBusy(false);
    }
  }
  const filteredEvents = events.data?.items ?? [];
  return (
    <div className="workbench-stack monitor-workspace">
      <a className="back-link" href={'#' + serviceMonitorPath()}>
        <ArrowLeft size={15} />
        返回服务管理
      </a>
      <PageHeader
        title={monitor.name}
        description=""
        action={
          canEdit && (
            <>
              <a
                className="button secondary small edit-action"
                href={'#' + serviceMonitorPath(id) + '/edit'}
              >
                <Pencil size={15} />
                编辑
              </a>
              {monitor.revision > 0 && (
                <DeleteIconButton
                  label="移除监控服务"
                  onClick={() => {
                    setError('');
                    setDeleting(true);
                  }}
                />
              )}
            </>
          )
        }
      />
      <div className="monitor-heading-meta">
        {monitor.projectId && monitor.serviceId ? (
          <a
            className="text-link"
            href={
              '#' +
              projectResourcePath(monitor.projectId, {
                resource: 'services',
                serviceId: monitor.serviceId,
              })
            }
          >
            {monitor.projectName} / {monitor.serviceName}
          </a>
        ) : null}
        {monitor.runtimeName && (
          <span>
            运行名 · <code>{monitor.runtimeName}</code>
          </span>
        )}
      </div>
      <nav className="record-tabs workbench-tabs monitor-tabs" aria-label="服务详情">
        <a
          href={'#' + serviceMonitorPath(id, selected)}
          aria-current={overview ? 'page' : undefined}
          className={overview ? 'active' : ''}
        >
          <Activity size={15} />
          运行状态
        </a>
        <a
          href={'#' + serviceInstancesPath(id, selected)}
          aria-current={instances ? 'page' : undefined}
          className={instances ? 'active' : ''}
        >
          实例管理
        </a>
        {withLogs && (
          <a
            href={'#' + serviceMonitorLogPath(id, selected)}
            aria-current={logs ? 'page' : undefined}
            className={logs ? 'active' : ''}
          >
            <ScrollText size={15} />
            服务日志
          </a>
        )}
      </nav>
      <ErrorBanner error={!deleting ? error : undefined} />
      {monitor.serviceId && overview && !selected && <DiscoveryIssues id={id} canEdit={canEdit} />}
      {eventId && filteredEvents[0] && (
        <MonitorEventDetail event={filteredEvents[0]} canEdit={canEdit} />
      )}
      {instances ? (
        <RegisteredInstances monitor={monitor} selected={selected} canEdit={canEdit} />
      ) : logs ? (
        <MonitorLogs
          key={id}
          monitor={monitor}
          canEdit={canEdit}
          sourceId={selected}
          initialInstance={query.get('instance') ?? ''}
        />
      ) : (
        <>
          <Section
            title="部署位置"
            body="compact"
            action={
              <>
                {selected && (
                  <a className="text-link" href={'#' + serviceMonitorPath(id)}>
                    查看全部位置
                  </a>
                )}
                {canEdit && locations.some((loc) => loc.monitorEnabled) && (
                  <button
                    className="button secondary small"
                    disabled={busy}
                    type="button"
                    onClick={() => void refresh()}
                  >
                    <RefreshCw size={15} />
                    {busy ? '正在检查…' : '立即检查'}
                  </button>
                )}
              </>
            }
          >
            {locations.length ? (
              <ul className="monitor-deployments">
                {locations.map((loc) => (
                  <LocationState key={loc.id} location={loc} monitor={monitor} />
                ))}
              </ul>
            ) : (
              <p className="mini-empty">
                {selected ? '此部署位置已不可用' : '尚未配置部署位置'}
                {canEdit && (
                  <>
                    {' '}
                    ·{' '}
                    <a className="text-link" href={'#' + serviceMonitorPath(id) + '/edit'}>
                      配置部署位置
                    </a>
                  </>
                )}
              </p>
            )}
          </Section>
          <Section title="监控事件" body="compact">
            <ErrorBanner error={events.error} retry={events.reload} />
            {events.loading ? (
              <Loading />
            ) : filteredEvents.length ? (
              <ul className="monitor-events">
                {filteredEvents.map((e) => (
                  <li key={e.id}>
                    <time>{formatTime(e.createdAt)}</time>
                    <strong>{monitorEventNames[e.kind]}</strong>
                    <a className="text-link" href={'#' + monitorEventPath(e)}>
                      {e.serverName}
                    </a>
                    <span>{e.message}</span>
                  </li>
                ))}
              </ul>
            ) : (
              !events.error && <p className="mini-empty">暂无监控事件</p>
            )}
            {!!(events.data?.nextCursor || cursors.length || eventId) && (
              <div className="workbench-actions">
                {eventId && <a href={'#' + serviceMonitorPath(id, selected)}>此位置的全部事件</a>}
                {!!cursors.length && (
                  <button
                    className="button secondary small"
                    onClick={() => setCursors((c) => c.slice(0, -1))}
                  >
                    上一页
                  </button>
                )}
                {events.data?.nextCursor && (
                  <button
                    className="button secondary small"
                    onClick={() => setCursors((c) => [...c, events.data!.nextCursor!])}
                  >
                    下一页
                  </button>
                )}
              </div>
            )}
          </Section>
        </>
      )}
      {deleting && (
        <Confirm
          title="移除监控服务"
          description={'确定移除「' + monitor.name + '」的监控配置及其采集日志和事件？'}
          label="移除"
          destructive
          busy={busy}
          error={error}
          onClose={() => {
            if (!busy) {
              setDeleting(false);
              setError('');
            }
          }}
          onConfirm={() => void discard()}
        />
      )}
    </div>
  );
}
function MonitorRecordPage({
  id,
  edit,
  query,
  canEdit,
}: {
  id: string;
  edit: boolean;
  query: URLSearchParams;
  canEdit: boolean;
}) {
  const detail = useResource<ServiceMonitorRecord>(
    '/service-monitors/' + encodeURIComponent(id),
    edit ? 0 : 15000,
  );
  if (detail.loading) return <Loading />;
  if (!detail.data)
    return <ErrorBanner error={detail.error || '服务不可用'} retry={detail.reload} />;
  return (
    <>
      <ErrorBanner error={detail.error} retry={detail.reload} />
      {edit && canEdit ? (
        <MonitorEditor record={detail.data} query={query} />
      ) : (
        <MonitorDetail
          key={query.toString()}
          monitor={detail.data}
          query={query}
          canEdit={canEdit}
          reload={detail.reload}
        />
      )}
    </>
  );
}
export default function ServiceMonitor({
  path,
  query,
  user,
}: {
  path: string;
  query: URLSearchParams;
  user: User;
}) {
  const [, , id, action] = path.split('/');
  const canEdit = user.role === 'ADMIN' || user.role === 'OPERATOR';
  if (!id) return <ServiceManagementList canEdit={canEdit} params={query} />;
  if (id === 'new')
    return canEdit ? (
      <MonitorEditor query={query} />
    ) : (
      <ErrorBanner error="当前账号没有添加服务的权限。" />
    );
  return (
    <MonitorRecordPage key={id} id={id} edit={action === 'edit'} query={query} canEdit={canEdit} />
  );
}
