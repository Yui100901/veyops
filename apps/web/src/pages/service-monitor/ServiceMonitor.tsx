import { useState } from 'react';
import { Activity, ArrowLeft, Pencil, Plus, RefreshCw, ScrollText } from 'lucide-react';
import { formatTime, message, navigate, post, remove, useResource } from '../../api';
import {
  Confirm,
  DeleteIconButton,
  ErrorBanner,
  Field,
  Loading,
  PageHeader,
  RefreshButton,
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
import { MonitorEditor } from './MonitorEditor';
import { MonitorLogs } from './MonitorLogs';
import {
  runtimeLabels,
  selectorLabels,
  selectorValue,
  type MonitorLocation,
  type ServiceMonitorRecord,
} from './monitor-types';
import { serviceMonitorLogPath, serviceMonitorPath } from './service-monitor-route';
import './service-monitor.css';

function State({ status, count }: { status: MonitorStatus; count?: number }) {
  return (
    <span className={'status ' + monitorStatusTone(status)}>
      {monitorStatusNames[status]}
      {count !== undefined && ' ' + count}
    </span>
  );
}
function MonitorList({ canEdit }: { canEdit: boolean }) {
  const list = useResource<{ items: ServiceMonitorRecord[] }>('/service-monitors', 15000);
  const [query, setQuery] = useState(''),
    [scope, setScope] = useState('');
  const needle = query.trim().toLowerCase();
  const rows = (list.data?.items ?? []).filter(
    (s) =>
      (!scope || (scope === 'project') === Boolean(s.projectId)) &&
      [
        s.name,
        s.serviceName,
        s.projectName,
        s.runtimeName,
        ...s.locations.map((loc) => loc.serverName),
      ].some((v) => v?.toLowerCase().includes(needle)),
  );
  return (
    <div className="workbench-stack monitor-workspace">
      <PageHeader
        title="服务监控"
        description=""
        action={
          <>
            <RefreshButton onClick={list.reload} />
            {canEdit && (
              <a className="button primary" href={'#' + serviceMonitorPath() + '/new'}>
                <Plus size={16} />
                添加监控服务
              </a>
            )}
          </>
        }
      />
      <div className="monitor-filters">
        <Field label="关键词">
          <input
            type="search"
            value={query}
            onChange={(e) => setQuery(e.target.value)}
            placeholder="搜索服务、项目或服务器"
          />
        </Field>
        <Field label="服务归属">
          <select value={scope} onChange={(e) => setScope(e.target.value)}>
            <option value="">全部</option>
            <option value="project">项目服务</option>
            <option value="system">系统服务</option>
          </select>
        </Field>
      </div>
      <ErrorBanner error={list.error} retry={list.reload} />
      {list.loading ? (
        <Loading />
      ) : (
        <Section title="监控服务" subtitle={'共 ' + rows.length + ' 个服务'}>
          {!rows.length ? (
            <p className="mini-empty">
              {query || scope ? '没有符合筛选条件的服务' : '尚未添加监控服务'}
            </p>
          ) : (
            <ul className="monitor-list">
              {rows.map((s) => {
                const counts = new Map<MonitorStatus, number>();
                for (const loc of s.locations.filter((l) => l.monitorEnabled)) {
                  const status = loc.observation?.status ?? 'PENDING';
                  counts.set(status, (counts.get(status) ?? 0) + 1);
                }
                const targets = [...new Set(s.locations.map((l) => l.serverName))];
                return (
                  <li key={s.id}>
                    <div className="monitor-list-title">
                      <a className="text-link" href={'#' + serviceMonitorPath(s.id)}>
                        {s.name}
                      </a>
                      <small>
                        {s.projectName ?? '系统服务'}
                        {s.serviceName && s.serviceName !== s.name && ' / ' + s.serviceName}
                      </small>
                    </div>
                    <div className="monitor-target-summary">
                      <span>{s.locations.length} 个部署位置</span>
                      {targets.length > 0 && (
                        <small title={targets.join('、')}>{targets.join('、')}</small>
                      )}
                    </div>
                    <div className="monitor-statuses">
                      {counts.size ? (
                        [...counts].map(([status, count]) => (
                          <State key={status} status={status} count={count} />
                        ))
                      ) : (
                        <small>未启用状态监控</small>
                      )}
                    </div>
                    <a className="button secondary small" href={'#' + serviceMonitorLogPath(s.id)}>
                      <ScrollText size={15} />
                      查看日志
                    </a>
                  </li>
                );
              })}
            </ul>
          )}
        </Section>
      )}
    </div>
  );
}
function LocationState({
  location: loc,
  monitor,
}: {
  location: MonitorLocation;
  monitor: ServiceMonitorRecord;
}) {
  const observation = loc.observation;
  return (
    <li className="monitor-deployment">
      <div className="monitor-deployment-header">
        <h3>{loc.serverName}</h3>
        <span className="tag">{runtimeLabels[loc.type]}</span>
        {loc.monitorEnabled ? (
          <State status={observation?.status ?? 'PENDING'} />
        ) : (
          <span>状态监控已停用</span>
        )}
        {loc.logsEnabled && (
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
        <span>{loc.logsEnabled ? '采集日志' : '日志已停用'}</span>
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
  const logs = query.get('panel') === 'logs';
  const id = monitor.id,
    selected = query.get('locationId') ?? '';
  const events = useResource<{ items: MonitorEvent[] }>(
    !logs ? '/service-monitors/' + encodeURIComponent(id) + '/events' : null,
    15000,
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
      await post('/service-monitors/' + encodeURIComponent(id) + '/refresh');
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
  const filteredEvents = (events.data?.items ?? []).filter(
    (e) => !selected || e.locationId === selected,
  );
  return (
    <div className="workbench-stack monitor-workspace">
      <a className="back-link" href={'#' + serviceMonitorPath()}>
        <ArrowLeft size={15} />
        返回服务监控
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
        ) : (
          <span>系统服务</span>
        )}
        {monitor.runtimeName && (
          <span>
            运行名 · <code>{monitor.runtimeName}</code>
          </span>
        )}
      </div>
      <nav className="record-tabs workbench-tabs monitor-tabs" aria-label="服务监控详情">
        <a
          href={'#' + serviceMonitorPath(id, selected)}
          aria-current={!logs ? 'page' : undefined}
          className={!logs ? 'active' : ''}
        >
          <Activity size={15} />
          运行状态
        </a>
        <a
          href={'#' + serviceMonitorLogPath(id, selected)}
          aria-current={logs ? 'page' : undefined}
          className={logs ? 'active' : ''}
        >
          <ScrollText size={15} />
          服务日志
        </a>
      </nav>
      <ErrorBanner error={!deleting ? error : undefined} />
      {logs ? (
        <MonitorLogs key={id} monitor={monitor} canEdit={canEdit} sourceId={selected} />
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
                    <a className="text-link" href={'#' + serviceMonitorPath(id, e.locationId)}>
                      {e.serverName}
                    </a>
                    <span>{e.message}</span>
                  </li>
                ))}
              </ul>
            ) : (
              !events.error && <p className="mini-empty">暂无监控事件</p>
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
        <MonitorEditor record={detail.data} />
      ) : (
        <MonitorDetail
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
  const canEdit = user.role !== 'VIEWER';
  if (!id) return <MonitorList canEdit={canEdit} />;
  if (id === 'new')
    return canEdit ? <MonitorEditor /> : <ErrorBanner error="当前账号没有添加监控服务的权限。" />;
  return (
    <MonitorRecordPage key={id} id={id} edit={action === 'edit'} query={query} canEdit={canEdit} />
  );
}
