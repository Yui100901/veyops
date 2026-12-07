import { useState } from 'react';
import { RefreshCw } from 'lucide-react';
import { formatTime, message, post, useResource } from '../../api';
import { ErrorBanner, Field, Loading, Section } from '../../components';
import type { Service, ServiceLogCollection } from '../../models';
import { ServiceLogTerminal } from './ServiceLogTerminal';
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
interface Sources {
  items: LogSource[];
  retentionDays: number;
  maxEntriesPerSource: number;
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
  const sources = useResource<Sources>(base + '/sources', 15000);
  const [serverId, setServerId] = useState('');
  const [instance, setInstance] = useState('');
  const [refreshing, setRefreshing] = useState(false);
  const [error, setError] = useState('');
  const [instanceInput, setInstanceInput] = useState('');
  const all = sources.data?.items ?? [];
  const servers = new Map(all.map((s) => [s.serverId, s.serverName]));
  const selectedSources = all.filter((s) => !serverId || s.serverId === serverId);
  const url = new URLSearchParams({ limit: '50' });
  if (serverId) url.set('serverId', serverId);
  if (instance) url.set('instance', instance);
  const live = selectedSources.filter((s) => s.enabled);

  async function collect() {
    if (refreshing || !live.length) return;
    setRefreshing(true);
    setError('');
    try {
      await post(base + '/refresh', { sourceIds: live.map((s) => s.id) });
      await sources.reload();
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
              }}
            >
              <Field label="日志服务器">
                <select
                  value={serverId}
                  onChange={(e) => {
                    setServerId(e.target.value);
                    setInstance('');
                    setInstanceInput('');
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
            <ServiceLogTerminal
              key={base + '?' + url}
              base={base}
              query={url.toString()}
              onInstance={(value) => {
                setInstance(value);
                setInstanceInput(value);
              }}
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
