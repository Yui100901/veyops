import { ResourceLogs } from '../resources/ResourceLogs';
import { EventTimeline } from '../resources/ResourceEvents';
import { useState } from 'react';
import { RefreshCw } from 'lucide-react';
import { formatTime, message, navigate, post, useResource } from '../../api';
import { ErrorBanner, Field, Loading, Section } from '../../components';
import { ServiceLogTerminal } from '../projects/ServiceLogTerminal';
import {
  runtimeLabels,
  selectorValue,
  type MonitorSelector,
  type RuntimeType,
  type ServiceMonitorRecord,
} from './monitor-types';
import { serviceMonitorLogPath, serviceMonitorPath } from './service-monitor-route';
import '../projects/service-logs.css';

const statuses = {
  PENDING: '待采集',
  OK: '正常',
  ERROR: '采集失败',
  DISABLED: '已停用',
  COLLECTING: '采集中',
};
type Source = {
  id: string;
  serverId: string;
  serverName: string;
  type: RuntimeType;
  selector?: MonitorSelector;
  removed?: boolean;
  enabled: boolean;
  status: keyof typeof statuses;
  lastSuccessAt: number | null;
  lastAttemptAt: number | null;
  error: string | null;
};
type SourceList = { items: Source[]; retentionDays: number; maxEntriesPerSource: number };
const emptyFilters = { instance: '', q: '', from: '', to: '' };
export function MonitorLogs({
  monitor,
  sourceId,
  initialInstance = '',
  canEdit,
}: {
  monitor: ServiceMonitorRecord;
  sourceId: string;
  initialInstance?: string;
  canEdit: boolean;
}) {
  const base = '/service-monitors/' + encodeURIComponent(monitor.id) + '/logs';
  const enabled = useResource<{ enabled: string[] }>('/modules').data?.enabled ?? [];
  const sources = useResource<SourceList>(base + '/sources', 15000);
  const [draft, setDraft] = useState({ ...emptyFilters, instance: initialInstance });
  const [filters, setFilters] = useState({ ...emptyFilters, instance: initialInstance });
  const [filterError, setFilterError] = useState('');
  function changeInstance(instance: string) {
    setDraft((previous) => ({ ...previous, instance }));
    setFilters((previous) => ({ ...previous, instance }));
  }
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  const all = sources.data?.items ?? [];
  const locations = new Map(monitor.locations.map((loc) => [loc.id, loc]));
  function sourceName(s: Source) {
    const loc = locations.get(s.id);
    const selector = loc?.selector ?? s.selector;
    return [
      s.serverName,
      runtimeLabels[s.type],
      selector && selectorValue(s.type, selector, monitor.runtimeName),
      s.removed && '已移除',
    ]
      .filter(Boolean)
      .join(' · ');
  }
  const selected = all.filter((s) => !sourceId || s.id === sourceId);
  const liveIds = selected.filter((s) => s.enabled).map((s) => s.id);
  const params = new URLSearchParams({ limit: '50' });
  if (sourceId) params.set('sourceId', sourceId);
  if (filters.instance) params.set('instance', filters.instance);
  if (filters.q) params.set('q', filters.q);
  if (filters.from) params.set('from', String(Date.parse(filters.from)));
  if (filters.to) params.set('to', String(Date.parse(filters.to) + 999));
  async function collect() {
    if (busy || !liveIds.length) return;
    setBusy(true);
    setError('');
    try {
      await post(base + '/refresh', { sourceIds: liveIds });
      await sources.reload();
    } catch (cause) {
      setError(message(cause));
    } finally {
      setBusy(false);
    }
  }
  return (
    <Section
      title="服务日志"
      body="compact"
      action={
        canEdit &&
        liveIds.length > 0 && (
          <button
            type="button"
            className="button secondary small"
            disabled={busy}
            onClick={() => void collect()}
          >
            <RefreshCw size={15} />
            {busy ? '正在采集…' : '立即采集'}
          </button>
        )
      }
    >
      {enabled.includes('events') && (
        <EventTimeline url={'/service-monitors/' + encodeURIComponent(monitor.id) + '/timeline'} />
      )}
      {enabled.includes('logs') && (
        <ResourceLogs service admin={canEdit} modules={enabled} url={base + '/observations'} />
      )}
      <div className="service-log-panel">
        <ErrorBanner
          error={sources.error || error}
          retry={sources.error ? sources.reload : undefined}
        />
        {sources.loading ? (
          <Loading />
        ) : all.length > 0 ? (
          <>
            <form
              className="monitor-log-filters"
              onSubmit={(e) => {
                e.preventDefault();
                if (draft.from && draft.to && Date.parse(draft.from) > Date.parse(draft.to)) {
                  setFilterError('开始时间晚于结束时间。');
                  return;
                }
                setFilterError('');
                setFilters({ ...draft, q: draft.q.trim(), instance: draft.instance.trim() });
              }}
            >
              <div className="monitor-log-fields">
                <Field label="部署位置">
                  <select
                    value={sourceId}
                    onChange={(e) => {
                      changeInstance('');
                      navigate(serviceMonitorLogPath(monitor.id, e.target.value));
                    }}
                  >
                    <option value="">全部位置</option>
                    {sourceId && !all.some((s) => s.id === sourceId) && (
                      <option value={sourceId}>来源不可用</option>
                    )}
                    {all.map((s) => (
                      <option key={s.id} value={s.id}>
                        {sourceName(s)}
                      </option>
                    ))}
                  </select>
                </Field>
                <Field label="日志实例">
                  <input
                    value={draft.instance}
                    maxLength={180}
                    placeholder="容器 ID 或 systemd 单元名"
                    onChange={(e) => setDraft({ ...draft, instance: e.target.value })}
                  />
                </Field>
                <Field label="日志关键词">
                  <input
                    type="search"
                    value={draft.q}
                    maxLength={160}
                    placeholder="搜索日志内容"
                    onChange={(e) => setDraft({ ...draft, q: e.target.value })}
                  />
                </Field>
                <button type="submit" className="button secondary small">
                  查询日志
                </button>
                {Object.values(filters).some(Boolean) && (
                  <button
                    type="button"
                    className="button secondary small"
                    onClick={() => {
                      setFilters(emptyFilters);
                      setDraft(emptyFilters);
                      setFilterError('');
                    }}
                  >
                    重置查询
                  </button>
                )}
              </div>
              <details>
                <summary>
                  {filters.from || filters.to
                    ? '时间范围 · ' +
                      (filters.from.replace('T', ' ') || '最早') +
                      ' 至 ' +
                      (filters.to.replace('T', ' ') || '最新')
                    : '时间范围'}
                </summary>
                <div className="monitor-date-fields">
                  <Field label="开始时间">
                    <input
                      type="datetime-local"
                      step="1"
                      value={draft.from}
                      onChange={(e) => setDraft({ ...draft, from: e.target.value })}
                    />
                  </Field>
                  <Field label="结束时间">
                    <input
                      type="datetime-local"
                      step="1"
                      value={draft.to}
                      onChange={(e) => setDraft({ ...draft, to: e.target.value })}
                    />
                  </Field>
                </div>
              </details>
              <ErrorBanner error={filterError} />
            </form>
            {selected.length > 0 ? (
              <>
                <details className="service-log-sources">
                  <summary>采集来源（{selected.length}）</summary>
                  <ul>
                    {selected.map((s) => (
                      <li key={s.id}>
                        <strong>{sourceName(s)}</strong>
                        <span className={'service-log-status status-' + s.status.toLowerCase()}>
                          {statuses[s.status]}
                        </span>
                        <small>
                          {s.lastSuccessAt
                            ? '最近成功 ' + formatTime(s.lastSuccessAt)
                            : s.lastAttemptAt
                              ? '最近尝试 ' + formatTime(s.lastAttemptAt)
                              : '尚无采集记录'}
                        </small>
                        {s.error && <span className="service-log-source-error">{s.error}</span>}
                      </li>
                    ))}
                  </ul>
                </details>
                <ServiceLogTerminal
                  key={base + '?' + params}
                  base={base}
                  query={params.toString()}
                  onInstance={changeInstance}
                />
                {sources.data && (
                  <small className="field-note">
                    保留最近 {sources.data.retentionDays} 天，每个来源最多{' '}
                    {sources.data.maxEntriesPerSource} 条。
                  </small>
                )}
              </>
            ) : (
              <p className="mini-empty">此位置暂无日志来源。</p>
            )}
          </>
        ) : (
          !sources.error && (
            <p className="mini-empty">
              尚无采集来源。
              {canEdit && (
                <a className="text-link" href={'#' + serviceMonitorPath(monitor.id) + '/edit'}>
                  配置部署位置
                </a>
              )}
            </p>
          )
        )}
      </div>
    </Section>
  );
}
