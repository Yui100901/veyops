import { useState } from 'react';
import { RefreshCw } from 'lucide-react';
import { formatTime, message, post, useResource } from '../../api';
import { ErrorBanner, Field, Loading, Section } from '../../components';
import type { Service, ServiceLogCollection } from '../../models';
import { RuntimeNameHelp } from './ServiceLogSettings';

const statuses = {
  PENDING: '待采集',
  OK: '正常',
  ERROR: '采集失败',
  DISABLED: '已停用',
  COLLECTING: '采集中',
};
interface LogSource {
  id: string;
  serverId: string;
  serverName: string;
  type: ServiceLogCollection['mode'];
  enabled: boolean;
  status: keyof typeof statuses;
  lastAttemptAt: number | null;
  lastSuccessAt: number | null;
  error: string | null;
}
interface LogEntry {
  id: string;
  serverName: string;
  instance: string;
  instanceName: string;
  at: number;
  message: string;
  stream: string;
}
interface Sources {
  items: LogSource[];
  retentionDays: number;
  maxEntriesPerSource: number;
}
interface Entries {
  items: LogEntry[];
  nextCursor: string | null;
}

export function ProjectServiceLogs({
  projectId,
  service,
  canCollect,
}: {
  projectId: string;
  service: Service;
  canCollect: boolean;
}) {
  const base = `/projects/${projectId}/services/${service.id}/logs`;
  const sources = useResource<Sources>(base + '/sources');
  const [serverId, setServerId] = useState('');
  const [instance, setInstance] = useState('');
  const [cursor, setCursor] = useState('');
  const [refreshing, setRefreshing] = useState(false);
  const [error, setError] = useState('');
  const [reloadKey, setReloadKey] = useState(0);
  const [instanceInput, setInstanceInput] = useState('');
  const all = sources.data?.items ?? [];
  const servers = new Map(all.map((s) => [s.serverId, s.serverName]));
  const selectedSources = all.filter((s) => !serverId || s.serverId === serverId);
  const url = new URLSearchParams({ limit: '100' });
  if (serverId) url.set('serverId', serverId);
  if (instance) url.set('instance', instance);
  if (cursor) url.set('before', cursor);
  const live = selectedSources.filter((s) => s.enabled);

  async function collect() {
    if (refreshing || !live.length) return;
    setRefreshing(true);
    setError('');
    try {
      await post(base + '/refresh', { sourceIds: live.map((s) => s.id) });
      await sources.reload();
      setCursor('');
      setReloadKey((k) => k + 1);
    } catch (e) {
      setError(message(e));
    } finally {
      setRefreshing(false);
    }
  }

  return (
    <Section
      title="服务日志"
      body="compact"
      action={
        canCollect &&
        live.length > 0 && (
          <button
            type="button"
            className="button secondary small"
            onClick={() => void collect()}
            disabled={refreshing}
          >
            <RefreshCw size={15} />
            {refreshing ? '正在采集…' : '立即采集'}
          </button>
        )
      }
    >
      <div className="service-log-panel">
        <div className="service-log-identity">
          <span>
            固定运行名 <code>{service.runtimeName}</code>
          </span>
          <span>{service.logCollection?.enabled ? '已启用采集' : '未启用采集'}</span>
        </div>
        <ErrorBanner
          error={sources.error || error}
          retry={sources.error ? sources.reload : undefined}
        />
        {sources.loading && <Loading />}
        {all.length > 0 && (
          <>
            <details className="service-log-sources" open>
              <summary>采集来源（{all.length}）</summary>
              <ul>
                {all.map((s) => (
                  <li key={s.id}>
                    <strong>{s.serverName}</strong>
                    <span>{s.type === 'DOCKER' ? 'Docker' : 'systemd'}</span>
                    <span className={'service-log-status status-' + s.status.toLowerCase()}>
                      {statuses[s.status]}
                    </span>
                    <span className="muted">
                      {s.lastSuccessAt
                        ? '最近成功 ' + formatTime(s.lastSuccessAt)
                        : s.lastAttemptAt
                          ? '最近尝试 ' + formatTime(s.lastAttemptAt)
                          : '尚无采集记录'}
                    </span>
                    {s.error && <span className="service-log-source-error">{s.error}</span>}
                  </li>
                ))}
              </ul>
            </details>
            <form
              className="service-log-filters"
              onSubmit={(e) => {
                e.preventDefault();
                setInstance(instanceInput.trim());
                setCursor('');
                setReloadKey((k) => k + 1);
              }}
            >
              <Field label="日志服务器">
                <select
                  value={serverId}
                  onChange={(e) => {
                    setServerId(e.target.value);
                    setInstance('');
                    setInstanceInput('');
                    setCursor('');
                  }}
                >
                  <option value="">全部服务器</option>
                  {[...servers].map(([id, name]) => (
                    <option value={id} key={id}>
                      {name}
                    </option>
                  ))}
                </select>
              </Field>
              <Field label="日志实例">
                <input
                  value={instanceInput}
                  onChange={(e) => setInstanceInput(e.target.value)}
                  maxLength={180}
                  placeholder="容器 ID 或 systemd 单元名"
                />
              </Field>
              <button className="button secondary small" type="submit">
                查询日志
              </button>
            </form>
            <ServiceLogEntries
              key={base + url.toString() + reloadKey}
              path={base + '/entries?' + url}
              onInstance={(item) => {
                setInstance(item.instance);
                setInstanceInput(item.instance);
                setCursor('');
              }}
              onOlder={setCursor}
              onNewest={cursor ? () => setCursor('') : undefined}
            />
            {sources.data && (
              <span className="field-note">
                保留最近 {sources.data.retentionDays} 天，每个来源最多{' '}
                {sources.data.maxEntriesPerSource} 条。
              </span>
            )}
          </>
        )}
        {!sources.loading && !sources.error && !all.length && (
          <p className="field-note">尚无采集来源。可在服务编辑页设置日志类型和采集服务器。</p>
        )}
        {service.logCollection?.enabled && (
          <RuntimeNameHelp runtimeName={service.runtimeName} mode={service.logCollection.mode} />
        )}
      </div>
    </Section>
  );
}

function ServiceLogEntries({
  path,
  onInstance,
  onOlder,
  onNewest,
}: {
  path: string;
  onInstance: (entry: LogEntry) => void;
  onOlder: (cursor: string) => void;
  onNewest?: () => void;
}) {
  const list = useResource<Entries>(path);
  const nextCursor = list.data?.nextCursor;
  return (
    <>
      <ErrorBanner error={list.error} retry={list.reload} />
      {list.loading ? (
        <Loading />
      ) : list.data?.items.length ? (
        <ol className="service-log-entries" aria-label="日志记录">
          {list.data.items.map((row) => (
            <li key={row.id}>
              <div className="service-log-entry-meta">
                <time dateTime={new Date(row.at).toISOString()}>
                  {new Date(row.at).toLocaleString('zh-CN', { hour12: false })}
                </time>
                <span>{row.serverName}</span>
                <button
                  type="button"
                  title={'按实例筛选 ' + row.instance}
                  onClick={() => onInstance(row)}
                >
                  {row.instanceName || row.instance}
                </button>
                <span>{row.stream}</span>
              </div>
              <pre>{row.message}</pre>
            </li>
          ))}
        </ol>
      ) : (
        !list.error && <p className="field-note">当前条件下暂无日志。</p>
      )}
      {(nextCursor || onNewest) && (
        <div className="row-actions">
          {onNewest && (
            <button className="button secondary small" type="button" onClick={onNewest}>
              回到最新日志
            </button>
          )}
          {nextCursor && (
            <button
              className="button secondary small"
              type="button"
              onClick={() => onOlder(nextCursor)}
            >
              查看更早日志
            </button>
          )}
        </div>
      )}
    </>
  );
}
