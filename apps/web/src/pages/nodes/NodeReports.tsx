import { useState } from 'react';
import { Activity } from 'lucide-react';
import { useResource } from '../../api';
import { ErrorBanner, Loading, RefreshButton } from '../../components';
import {
  refKey,
  type Descriptor,
  type Summary,
  type Freshness,
  type NodeDetail,
  type Value,
  type Values,
  type VersionRef,
} from './model';

import { PropertyEvidence, type Check, type PropertyInfo } from './Properties';
const labels = { NEVER: '从未上报', FRESH: '正常', STALE: '已过期' };
type Series = VersionRef & {
  properties?: Record<string, PropertyInfo>;
  reportMode?: string;
  current: boolean;
  name: string;
  fields: Descriptor[];
  intervalSeconds?: number;
  freshness: Freshness;
  data?: Values;
  observedAt?: number;
  receivedAt?: number;
};
type Reading = VersionRef & {
  messageId: string;
  protocol?: string;
  historical?: boolean;
  retained?: boolean;
  observedAt: number;
  receivedAt: number;
  data: Values;
};
type Reports = {
  settings?: Check[];
  series: Series[];
  items: Reading[];
  nextCursor?: string;
  retentionDays: number;
};
const clock = new Intl.DateTimeFormat('zh-CN', {
  month: '2-digit',
  day: '2-digit',
  hour: '2-digit',
  minute: '2-digit',
  second: '2-digit',
  hour12: false,
});
function display(value: Value | null | undefined, unit?: string) {
  if (value == null) return '缺测';
  const text = typeof value === 'boolean' ? (value ? '是' : '否') : String(value);
  return text + (unit ? (unit === '%' ? '' : ' ') + unit : '');
}
export function ReportSummary({ summary }: { summary?: Summary[] }) {
  if (!summary) return <>无上报能力</>;
  if (!summary.length) return <>未设置摘要</>;
  if (summary.every((f) => f.freshness === 'NEVER')) return <>从未上报</>;
  return (
    <>
      {summary.map((f, i) => (
        <span
          className={'node-sample ' + f.freshness}
          key={refKey(f) + f.key}
          title={
            f.label +
            ' · ' +
            labels[f.freshness] +
            (f.observedAt ? ' · ' + clock.format(f.observedAt) : '')
          }
        >
          {i > 0 ? ' · ' : ''}
          {f.freshness === 'NEVER' ? '从未上报' : display(f.value, f.unit)}
          {f.freshness === 'STALE' ? '（已过期）' : ''}
        </span>
      ))}
    </>
  );
}

// Use observation timestamps for x, leave actual gaps for missing samples.
function Trend({
  field,
  rows,
  interval,
}: {
  field: Descriptor;
  rows: Reading[];
  interval?: number;
}) {
  const values = rows
    .map((r) => r.data[field.key])
    .filter((v): v is number => typeof v === 'number');
  if (!values.length) return <small>本页没有有效读数</small>;
  const min = Math.min(...values),
    max = Math.max(...values);
  const start = rows[0].observedAt,
    end = rows[rows.length - 1].observedAt;
  const points = rows.map((r) => {
    const value = r.data[field.key];
    if (typeof value !== 'number') return null;
    return {
      r,
      x: start === end ? 150 : 6 + (288 * (r.observedAt - start)) / (end - start),
      y: min === max ? 34 : 60 - 52 * ((value - min) / (max - min)),
      value,
    };
  });
  return (
    <>
      <svg
        viewBox="0 0 300 68"
        role="img"
        aria-label={field.label + '趋势，共 ' + values.length + ' 次有效采样'}
      >
        {[8, 34, 60].map((y) => (
          <line
            key={y}
            x1="4"
            x2="296"
            y1={y}
            y2={y}
            stroke="var(--border)"
            strokeDasharray="3 4"
          />
        ))}
        {points.map((p, i) => {
          if (!p) return null;
          const prev = points[i - 1];
          const adjacent =
            prev && (!interval || p.r.observedAt - prev.r.observedAt <= interval * 2000);
          return (
            <g key={p.r.messageId}>
              {adjacent && (
                <line
                  x1={prev.x}
                  x2={p.x}
                  y1={prev.y}
                  y2={p.y}
                  stroke="currentColor"
                  strokeWidth="1.8"
                />
              )}
              <circle cx={p.x} cy={p.y} r={values.length > 30 ? 1.9 : 3} fill="currentColor">
                <title>{clock.format(p.r.observedAt) + ' · ' + display(p.value, field.unit)}</title>
              </circle>
            </g>
          );
        })}
      </svg>
      <div className="node-line">
        <small>
          本页范围 {display(min, field.unit)} – {display(max, field.unit)}
        </small>
        <small>
          {rows.length - values.length > 0
            ? '缺测 ' + (rows.length - values.length) + ' 次'
            : values.length + ' 次采集'}
        </small>
      </div>
    </>
  );
}

export function NodeReports({ node }: { node: NodeDetail }) {
  const reports = node.bindings.filter((b) => b.direction === 'REPORT');
  if (!reports.length) return null;
  return (
    <ReportPanel
      key={node.id + reports.map(refKey).join(',')}
      id={node.id}
      initial={reports.find((b) => b.enabled && b.state === 'PUBLISHED') ?? reports[0]}
    />
  );
}

function ReportPanel({ id, initial }: { id: string; initial: VersionRef }) {
  const [selected, setSelected] = useState<VersionRef>(initial);
  const [pages, setPages] = useState<string[]>([]);
  const cursor = pages.at(-1);
  const params = new URLSearchParams({
    capability: selected.id,
    version: String(selected.version),
    limit: '40',
  });
  if (cursor) params.set('cursor', cursor);
  const { data, error, loading, reload } = useResource<Reports>(
    '/nodes/' + id + '/reports?' + params,
    cursor ? 0 : 15000,
  );
  const current = data?.series.find((s) => refKey(s) === refKey(selected));
  if (error) return <ErrorBanner error={error} retry={reload} />;
  if (loading || !data) return <Loading />;
  if (!current) return <ErrorBanner error="上报配置已变化，请刷新节点详情。" retry={reload} />;
  const rows = data.items.filter((r) => refKey(r) === refKey(selected)).reverse();
  return (
    <section className="node-stack node-reports">
      <div className="node-line">
        <div className="node-actions">
          <Activity size={17} />
          <h3>采集数据</h3>
          <span
            className={
              'node-badge ' +
              (current.current && current.freshness === 'FRESH' ? 'ACTIVE' : 'PAUSED')
            }
          >
            {current.current ? labels[current.freshness] : '历史版本'}
          </span>
        </div>
        <div className="node-actions">
          <select
            aria-label="上报能力和版本"
            value={refKey(selected)}
            onChange={(e) => {
              const ref = data.series.find((s) => refKey(s) === e.target.value);
              if (ref) {
                setSelected({ id: ref.id, version: ref.version });
                setPages([]);
              }
            }}
          >
            {data.series.map((s) => (
              <option key={refKey(s)} value={refKey(s)}>
                {s.name} · v{s.version}
                {s.current ? '' : '（历史）'}
              </option>
            ))}
          </select>
          <RefreshButton
            onClick={() => {
              setPages([]);
              void reload();
            }}
          />
        </div>
      </div>
      {current.observedAt && current.receivedAt ? (
        <p className="node-dim">
          {current.reportMode === 'DELTA' ? '增量更新' : '整包快照'} · 最近采集{' '}
          {clock.format(current.observedAt)} · 接收 {clock.format(current.receivedAt)}
          {current.intervalSeconds ? ' · 周期 ' + current.intervalSeconds + ' 秒' : ''}
        </p>
      ) : (
        <div className="node-note">暂无采样。请检查设备身份与上报周期。</div>
      )}
      {current.current && current.freshness === 'STALE' && (
        <p className="node-note">已超过两个上报周期。下方保留最后一次读数，请核实设备连接。</p>
      )}
      <div className="node-field-grid">
        {current.fields.map((field) => (
          <article className="node-reading" key={field.key}>
            <div className="node-line">
              <span>{field.label}</span>
              <strong>{current.data ? display(current.data[field.key], field.unit) : '—'}</strong>
            </div>
            <PropertyEvidence
              info={current.properties?.[field.key]}
              checks={(data.settings ?? []).filter(
                (x) => x.key === field.key && x.id === current.id && x.version === current.version,
              )}
              unit={field.unit}
            />
            {rows.length > 0 && (field.type === 'number' || field.type === 'integer') && (
              <Trend
                field={field}
                rows={rows}
                interval={field.intervalSeconds ?? current.intervalSeconds}
              />
            )}
          </article>
        ))}
      </div>
      <div className="node-line">
        <small>历史保留 {data.retentionDays} 天 · 趋势按本页采集时间绘制</small>
        <div className="node-actions">
          {cursor && (
            <button className="text-button" onClick={() => setPages(pages.slice(0, -1))}>
              较新记录
            </button>
          )}
          {data.nextCursor && (
            <button className="text-button" onClick={() => setPages([...pages, data.nextCursor!])}>
              较早记录
            </button>
          )}
        </div>
      </div>
      {rows.length > 0 ? (
        <details className="node-preview">
          <summary>
            查看本页历史 · {rows.length} 条 · {clock.format(rows[0].observedAt)} 至{' '}
            {clock.format(rows[rows.length - 1].observedAt)}
          </summary>
          <div className="node-report-log">
            {data.items.map((r) => (
              <div className="node-line" key={r.messageId}>
                <span>
                  采集 {clock.format(r.observedAt)}
                  <small>
                    接收 {clock.format(r.receivedAt)} · {r.protocol ?? 'HTTPS'}
                    {r.retained ? ' · 保留快照' : ''}
                    {r.historical ? ' · 离线补传' : ''}
                  </small>
                </span>
                <span>
                  {current.fields
                    .map((f) => f.label + ' ' + display(r.data[f.key], f.unit))
                    .join(' · ')}
                </span>
              </div>
            ))}
          </div>
        </details>
      ) : (
        current.data && <p className="node-dim">保留期内没有历史记录。</p>
      )}
    </section>
  );
}
