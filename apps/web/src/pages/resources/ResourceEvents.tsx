import { useState } from 'react';
import { Radio } from 'lucide-react';
import { formatTime, message, post, remove, useResource } from '../../api';
import { ErrorBanner, Field, Loading, RefreshButton } from '../../components';
import './events.css';

type Event = {
  id: string;
  eventType: string;
  typeVersion: number;
  level: string;
  live: boolean;
  occurredAt: number;
  receivedAt: number;
  eventKey: string;
  traceId: string;
  causeId?: string;
  origin: string;
  data: Record<string, unknown>;
  capability: { id: string; version: number };
  evidence?: {
    protocol?: string;
    retained?: boolean;
    locationId?: string;
    logId?: string;
    ruleId?: string;
    ruleVersion?: number;
  };
};
type Presence = { id: string; version: number; state: string; protocol: string; lastLive: number };
type Feed = { items: Event[]; nextCursor?: string; presence?: Presence[] };
const levels: Record<string, string> = {
  INFO: '信息',
  WARNING: '警告',
  ERROR: '故障',
  RECOVERY: '恢复',
};
const connection: Record<string, string> = { UNKNOWN: '确认中', ONLINE: '在线', OFFLINE: '离线' };
function EventItem({ row }: { row: Event }) {
  const source = row.evidence;
  return (
    <details className="resource-fact">
      <summary>
        <span className={'event-severity ' + row.level}>{levels[row.level]}</span>
        <strong>{row.eventType}</strong>
        <small>
          v{row.typeVersion} · {row.live ? '实时' : source?.retained ? '保留消息' : '历史或抑制'}
        </small>
        <time>{formatTime(row.occurredAt)}</time>
      </summary>
      <div className="fact-body">
        <span>
          来源 {source?.protocol || row.origin}{' '}
          {row.capability.id && row.capability.id + ' v' + row.capability.version} · 接收{' '}
          {formatTime(row.receivedAt)}
        </span>
        <span>事件编号 {row.eventKey}</span>
        <span>追踪编号 {row.traceId}</span>
        {row.causeId && <span>原因 {row.causeId}</span>}
        {source?.locationId && <span>监控位置 {source.locationId}</span>}
        {source?.logId && (
          <span>
            日志 {source.logId} · 规则 {source.ruleId} v{source.ruleVersion}
          </span>
        )}
        {Object.keys(row.data).length > 0 && <pre>{JSON.stringify(row.data, null, 2)}</pre>}
      </div>
    </details>
  );
}
export function EventTimeline({ url, expanded = false }: { url: string; expanded?: boolean }) {
  const [open, setOpen] = useState(expanded);
  const [level, setLevel] = useState('');
  const [topic, setTopic] = useState('');
  const [pages, setPages] = useState<string[]>([]);
  const params = new URLSearchParams({ level, limit: '15' });
  const cursor = pages.at(-1);
  if (cursor) params.set('cursor', cursor);
  if (topic) params.set('eventType', topic);
  const { data, error, reload, loading } = useResource<Feed>(
    open ? url + '?' + params : null,
    cursor ? 0 : 15000,
  );
  return (
    <section className="resource-events" aria-label="事件时间线">
      <button
        type="button"
        className="text-button"
        aria-expanded={open}
        onClick={() => setOpen(!open)}
      >
        <Radio size={16} />
        事件时间线 {open ? '收起' : '展开'}
      </button>
      {open && (
        <>
          <div className="fact-tools">
            <select
              value={level}
              aria-label="事件等级"
              onChange={(e) => {
                setPages([]);
                setLevel(e.target.value);
              }}
            >
              <option value="">全部等级</option>
              {Object.entries(levels).map(([k, name]) => (
                <option key={k} value={k}>
                  {name}
                </option>
              ))}
            </select>
            <form
              onSubmit={(e) => {
                e.preventDefault();
                setTopic(String(new FormData(e.currentTarget).get('topic') ?? '').trim());
                setPages([]);
              }}
            >
              <input
                name="topic"
                aria-label="事件类型筛选"
                placeholder="例如 device.button"
                maxLength={128}
              />
              <button className="button secondary small">筛选</button>
            </form>
            <RefreshButton
              onClick={() => {
                setPages([]);
                void reload();
              }}
            />
          </div>
          {error ? (
            <ErrorBanner error={error} retry={reload} />
          ) : loading && !data ? (
            <Loading />
          ) : (
            <>
              {data?.presence?.map((p) => (
                <small key={p.id + p.version}>
                  {p.id} v{p.version} · {p.protocol} · {connection[p.state]} · 最近活动{' '}
                  {formatTime(p.lastLive)}
                </small>
              ))}
              {!data?.items.length && <span className="muted">近 30 天没有匹配事件</span>}
              {data?.items.map((row) => (
                <EventItem row={row} key={row.id} />
              ))}
              <div className="fact-tools">
                {pages.length > 0 && (
                  <button className="text-button" onClick={() => setPages(pages.slice(0, -1))}>
                    上一页事件
                  </button>
                )}
                {data?.nextCursor && (
                  <button
                    className="text-button"
                    onClick={() => setPages([...pages, data.nextCursor!])}
                  >
                    更早的事件
                  </button>
                )}
              </div>
            </>
          )}
        </>
      )}
    </section>
  );
}

type Sub = {
  id: string;
  eventType: string;
  typeVersion: number;
  enabled: number;
  destination: string;
};
type Delivery = { id: string; status: string; event?: Event; attempts: number; reason: string };
const statuses: Record<string, string> = {
  PENDING: '待处理',
  RETRY: '等待重试',
  DELIVERED: '已投递',
  FAILED: '处理失败',
  SUPPRESSED: '已抑制',
};
export function EventSubscriptions({ url, canNotify }: { url: string; canNotify: boolean }) {
  const [open, setOpen] = useState(false);
  const [selected, setSelected] = useState('');
  const [error, setError] = useState('');
  const [busy, setBusy] = useState(false);
  const list = useResource<{ items: Sub[] }>(open ? url : null);
  const rows = useResource<{ items: Delivery[] }>(
    open && selected ? url + '/' + selected + '/deliveries' : null,
    7000,
  );
  async function change(values?: FormData, id?: string) {
    setBusy(true);
    setError('');
    try {
      if (values) {
        const v = await post<{ id: string }>(url, {
          eventType: values.get('eventType'),
          typeVersion: Number(values.get('typeVersion')),
          destination: values.get('destination'),
        });
        setSelected(v.id);
      } else if (id) {
        await remove(url + '/' + id);
        setSelected('');
      }
      await list.reload();
    } catch (e) {
      setError(message(e));
    } finally {
      setBusy(false);
    }
  }
  return (
    <section className="resource-events">
      <button
        type="button"
        className="text-button"
        aria-expanded={open}
        onClick={() => setOpen(!open)}
      >
        管理事件订阅
      </button>
      {open && (
        <>
          <form
            className="fact-tools"
            onSubmit={(e) => {
              e.preventDefault();
              void change(new FormData(e.currentTarget));
            }}
          >
            <Field label="事件类型">
              <input name="eventType" required maxLength={128} placeholder="device.button" />
            </Field>
            <Field label="版本">
              <input
                name="typeVersion"
                required
                defaultValue={1}
                min={1}
                max={1000000}
                type="number"
              />
            </Field>
            <Field label="接收方式">
              <select name="destination">
                <option value="INBOX">订阅记录</option>
                {canNotify && <option value="NOTICE">站内通知</option>}
              </select>
            </Field>
            <button className="button secondary" disabled={busy}>
              订阅
            </button>
          </form>
          {(error || list.error || rows.error) && (
            <ErrorBanner error={error || list.error || rows.error} />
          )}
          {list.data?.items.map((s) => (
            <div className="fact-tools" key={s.id}>
              <button className="text-button" onClick={() => setSelected(s.id)}>
                {s.eventType} v{s.typeVersion} ·{' '}
                {s.destination === 'INBOX' ? '订阅记录' : '站内通知'}
              </button>
              {s.enabled ? (
                <button
                  className="text-button"
                  disabled={busy}
                  onClick={() => void change(undefined, s.id)}
                >
                  取消订阅
                </button>
              ) : (
                '已取消'
              )}
            </div>
          ))}
          {selected && rows.data && (
            <>
              <strong>最近投递</strong>
              {!rows.data.items.length && <small>订阅后收到的事件将在这里显示</small>}
              {rows.data.items.map((d) => (
                <div key={d.id}>
                  <small>
                    {statuses[d.status]} · 第 {d.attempts} 次 {d.reason}
                  </small>
                  {d.event && <EventItem row={d.event} />}
                </div>
              ))}
            </>
          )}
        </>
      )}
    </section>
  );
}
