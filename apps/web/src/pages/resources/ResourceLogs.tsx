import { useEffect, useRef, useState } from 'react';
import { ScrollText } from 'lucide-react';
import { api, formatTime, message, useResource } from '../../api';
import { ErrorBanner, Loading, RefreshButton } from '../../components';
import type { Binding } from '../nodes/model';
import { LogRules } from './LogRules';
import './logs.css';

import { levels, outcome } from './log-model';
type Match = {
  ruleId: string;
  version: number;
  resultId: string;
  status: string;
  reason: string;
  live: boolean;
};
type Line = {
  id: string;
  message: string;
  observedAt: number;
  receivedAt: number;
  level: string;
  live: boolean;
  protocol: string;
  capabilityId: string;
  version: number;
  matches: Match[];
  diagnostic?: string;
  locationId?: string;
};
type Page = {
  items: Line[];
  before?: string;
  after: string;
  hasMore: boolean;
  retentionDays: number;
  maxEntries: number;
};
type Props = {
  url: string;
  admin?: boolean;
  bindings?: Binding[];
  targets?: string[];
  modules?: string[];
  service?: boolean;
};

function LogReader({ query }: { query: string }) {
  const [live, setLive] = useState(true);
  const [cursor, setCursor] = useState('');
  const [refresh, setRefresh] = useState(0);
  const paused = useRef<Page | undefined>(undefined);
  const [result, setResult] = useState<Page>();
  const [error, setError] = useState('');
  useEffect(() => {
    let active = true;
    const abort = new AbortController();
    let timer: ReturnType<typeof setTimeout>;
    async function load(next: string, previous?: Page) {
      try {
        const partial = await api<Page>(query + next, { signal: abort.signal });
        if (!active) return;
        if (!live && !cursor && paused.current) {
          timer = setTimeout(() => void load('&after=' + encodeURIComponent(partial.after)), 5000);
          return;
        }
        const data = previous
          ? {
              ...partial,
              before: previous.before,
              items: [...partial.items, ...previous.items].slice(0, 200),
            }
          : partial;
        setError('');
        setResult(data);
        if (live) {
          const pending = data.items.some((r) => r.matches.some((m) => m.status === 'PENDING'));
          if (pending || data.items.length >= 200) timer = setTimeout(() => void load(''), 2500);
          else
            timer = setTimeout(
              () => void load('&after=' + encodeURIComponent(data.after), data),
              partial.hasMore && previous ? 100 : 2500,
            );
        }
      } catch (e) {
        if (active) {
          paused.current = undefined;
          setResult(undefined);
          setError(message(e));
        }
      }
    }
    if (!live && cursor) void load('&before=' + encodeURIComponent(cursor));
    else if (paused.current)
      void load('&after=' + encodeURIComponent(paused.current.after), paused.current);
    else void load('');
    return () => {
      active = false;
      abort.abort();
      clearTimeout(timer);
    };
  }, [query, refresh, cursor, live]);
  return (
    <>
      <div className="log-controls">
        <button
          type="button"
          className="button secondary small"
          onClick={() => {
            paused.current = cursor ? undefined : result;
            setCursor('');
            setLive(!live);
          }}
        >
          {live ? '暂停滚动' : '续读最新日志'}
        </button>
        <RefreshButton
          onClick={() => {
            paused.current = undefined;
            setRefresh(refresh + 1);
          }}
        />
        {result && (
          <small>
            保留 {result.retentionDays} 天 · 最多 {result.maxEntries} 条
          </small>
        )}
      </div>
      {error ? (
        <ErrorBanner error={error} />
      ) : !result ? (
        <Loading />
      ) : !result.items.length ? (
        <small>没有匹配的日志</small>
      ) : (
        <>
          <div className="resource-lines" role="log" aria-label="脱敏日志" aria-live="off">
            {result.items.map((row) => (
              <details key={row.id}>
                <summary>
                  <span className={'line-level ' + row.level}>{row.level}</span>{' '}
                  <time>{formatTime(row.observedAt)}</time> · {row.protocol}{' '}
                  {!row.live ? '· 历史' : ''} <code>{row.message}</code>
                  {row.diagnostic === 'TOO_LONG' && <strong>已截断</strong>}
                  {row.matches
                    .filter((m) => m.status !== 'UNMATCHED')
                    .map((m) => (
                      <strong key={m.ruleId + m.version}>{outcome[m.status]}</strong>
                    ))}
                </summary>
                <div>日志编号 {row.id}</div>
                <div>
                  {row.capabilityId ? row.capabilityId + ' v' + row.version : row.locationId} · 接收{' '}
                  {formatTime(row.receivedAt)}
                </div>
                {row.matches.map((m) => (
                  <div key={m.ruleId + m.version}>
                    {m.live ? '实时' : '历史'} · 规则 {m.ruleId} v{m.version} · {outcome[m.status]}{' '}
                    {m.reason || m.resultId}
                  </div>
                ))}
              </details>
            ))}
          </div>
          {result.before && (
            <button
              className="text-button"
              type="button"
              onClick={() => {
                setCursor(result.before!);
                setLive(false);
              }}
            >
              更早的日志
            </button>
          )}
        </>
      )}
    </>
  );
}
export function ResourceLogs({
  url,
  admin = false,
  bindings,
  targets,
  modules,
  service = false,
}: Props) {
  const [open, setOpen] = useState(false);
  const [keyword, setKeyword] = useState('');
  const [level, setLevel] = useState('');
  const [target, setTarget] = useState(targets?.[0] ?? '');
  const [logId, setLogId] = useState('');
  const query =
    url + '?' + new URLSearchParams({ level, q: keyword, nodeId: target, logId, limit: '60' });
  const me = useResource<{ role: string }>(open && service && admin ? '/auth/me' : null);
  return (
    <section className="resource-logs" aria-label="资源日志">
      <button
        type="button"
        className="text-button"
        aria-expanded={open}
        onClick={() => setOpen(!open)}
      >
        <ScrollText size={16} />
        {service ? '日志提取与追溯' : '运行日志'} {open ? '收起' : '展开'}
      </button>
      {open && (
        <>
          <form
            className="log-controls"
            onSubmit={(e) => {
              e.preventDefault();
              const d = new FormData(e.currentTarget);
              setKeyword(String(d.get('query') || ''));
              setLogId(String(d.get('logId') || ''));
            }}
          >
            {targets && targets.length > 1 && (
              <select
                aria-label="日志节点"
                value={target}
                onChange={(e) => setTarget(e.target.value)}
              >
                {targets.map((n) => (
                  <option key={n}>{n}</option>
                ))}
              </select>
            )}
            <select aria-label="日志级别" value={level} onChange={(e) => setLevel(e.target.value)}>
              <option value="">全部级别</option>
              {levels.map((l) => (
                <option key={l}>{l}</option>
              ))}
            </select>
            <input name="query" aria-label="查找日志" placeholder="查找日志" maxLength={128} />
            <input name="logId" aria-label="查找日志编号" placeholder="日志编号" />
            <button type="submit" className="button small secondary">
              查询日志
            </button>
          </form>
          <LogReader key={query} query={query} />
          {admin && (!service || me.data?.role === 'ADMIN') && (
            <LogRules
              url={url + '/rules'}
              bindings={bindings}
              modules={modules ?? []}
              service={service}
            />
          )}
        </>
      )}
    </section>
  );
}
