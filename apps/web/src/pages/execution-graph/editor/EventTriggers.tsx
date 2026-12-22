import { useState } from 'react';
import { message, post, useResource } from '../../../api';
import { ErrorBanner, Loading, RefreshButton, Status } from '../../../components';
import { EventTriggerEditor, type Catalog, type Subscription } from './EventTriggerEditor';
import { triggerDate, type TriggerFlow } from './graph-trigger-model';

type Delivery = {
  eventId: string;
  revision: number;
  status: string;
  reason: string;
  attempts: number;
  duplicates: number;
  eventType: string;
  resourceId: string;
  traceId: string;
  depth: number;
  causeId?: string;
  runId?: string;
  runStatus?: string;
  occurredAt: number;
  updatedAt: number;
};
function History({ url, onRun }: { url: string; onRun: (id: string) => void }) {
  const list = useResource<{ items: Delivery[] }>(url, 6000);
  return (
    <section aria-label="事件投递历史" className="event-trigger-history">
      <div className="heading-actions">
        <strong>最近投递</strong>
        <RefreshButton onClick={list.reload} />
      </div>
      <ErrorBanner error={list.error} />
      {list.loading ? (
        <Loading />
      ) : list.data?.items.length === 0 ? (
        <p className="field-note">暂无匹配的事件。</p>
      ) : null}
      {list.data?.items.map((d) => (
        <article key={d.eventId + '-' + d.revision}>
          <strong>
            {d.eventType} · 修订 {d.revision}
          </strong>
          <p>
            {d.reason ||
              (
                { PENDING: '排队中', RETRY: '等待重试', DELIVERED: '已派发' } as Record<
                  string,
                  string
                >
              )[d.status] ||
              d.status}
          </p>
          <small>
            {triggerDate(d.occurredAt)} · 尝试 {d.attempts} 次 · 重复 {d.duplicates} 次
          </small>
          {d.runId && (
            <div className="heading-actions">
              {d.runStatus && <Status value={d.runStatus} />}
              <button className="text-button" onClick={() => onRun(d.runId!)}>
                查看运行
              </button>
            </div>
          )}
          <details>
            <summary>追踪与来源</summary>
            <small>来源 {d.resourceId}</small>
            <small>事件 {d.eventId}</small>
            <small>
              追踪 {d.traceId} · 深度 {d.depth}
            </small>
            {d.causeId && <small>上游证据 {d.causeId}</small>}
          </details>
        </article>
      ))}
    </section>
  );
}

export function EventTriggers({
  path,
  entry,
  flows,
  onRun,
  latestVersion,
}: {
  path: string;
  entry: string;
  flows: TriggerFlow[];
  onRun: (id: string) => void;
  latestVersion: number | null;
}) {
  const modules = useResource<{ enabled: string[] }>('/modules');
  const enabled = modules.data?.enabled ?? [];
  const url = path + '/event-triggers';
  const [open, setOpen] = useState(false);
  const list = useResource<Catalog>(open && enabled.includes('events') ? url : null);
  const [editing, setEditing] = useState<Subscription | 'new'>();
  const [selected, setSelected] = useState('');
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  const allowed = flows.find((f) => f.id === entry)?.allowedSources?.includes('RESOURCE_EVENT');
  if (!enabled.includes('events')) return null;
  const rules = list.data?.items.filter((x) => x.rule.flowId === entry) ?? [];
  async function pause(r: Subscription) {
    setBusy(true);
    setError('');
    try {
      await post(url + '/' + r.id + '/pause', { expectedRevision: r.revision });
      await list.reload();
    } catch (e) {
      setError(message(e));
    } finally {
      setBusy(false);
    }
  }
  const ready = allowed && !!latestVersion && latestVersion === list.data?.publishedVersion;
  return (
    <section className="event-trigger-rules" aria-label="资源事件订阅">
      <div className="heading-actions">
        <button
          type="button"
          className="text-button"
          aria-expanded={open}
          onClick={() => setOpen(!open)}
        >
          资源事件订阅
        </button>
        {open && <RefreshButton onClick={list.reload} />}
      </div>
      {open && (
        <>
          <ErrorBanner error={error || list.error} />
          {list.loading && <Loading />}
          {list.data && (
            <>
              {!ready && (
                <p className="field-note">
                  请在开始节点允许资源事件，发布后在当前版本配置订阅。需要提前授权设备动作时，可复制编号{' '}
                  <code>{list.data.suggestedId}</code> 和入口 <code>{entry}</code>
                  ，发布后用同一编号创建订阅。
                </p>
              )}
              {!editing && ready && (
                <button
                  type="button"
                  className="button secondary small"
                  onClick={() => setEditing('new')}
                >
                  添加事件订阅
                </button>
              )}
              {editing && ready && (
                <EventTriggerEditor
                  item={editing === 'new' ? undefined : editing}
                  url={url}
                  modules={enabled}
                  catalog={list.data}
                  flows={flows}
                  entry={entry}
                  onClose={(id) => {
                    setEditing(undefined);
                    if (id) {
                      setSelected(id);
                      void list.reload();
                    }
                  }}
                />
              )}
              {rules.map((r) => (
                <article className="graph-properties" key={r.id}>
                  <div className="heading-actions">
                    <strong>{r.rule.name}</strong>
                    <Status
                      value={
                        !r.enabled
                          ? 'DISABLED'
                          : r.rule.version === list.data?.publishedVersion
                            ? 'ACTIVE'
                            : 'NEEDS_ATTENTION'
                      }
                    />
                  </div>
                  <small>
                    {r.rule.eventType} v{r.rule.typeVersion} · {r.count} 个来源
                  </small>
                  <small>
                    入口 v{r.rule.version} · 规则修订 {r.revision} · 有效期 {r.rule.maxAgeSeconds}{' '}
                    秒
                  </small>
                  <small>规则编号 {r.id}</small>
                  {r.enabled && r.rule.version !== list.data?.publishedVersion && (
                    <p className="field-note">发布版本已变更，重新预检后才能触发。</p>
                  )}
                  <div className="heading-actions">
                    {ready && (
                      <button
                        type="button"
                        className="text-button"
                        disabled={!!editing || busy}
                        onClick={() => setEditing(r)}
                      >
                        {r.enabled ? '编辑订阅' : '重新预检'}
                      </button>
                    )}
                    {r.enabled && (
                      <button
                        type="button"
                        className="text-button"
                        disabled={!!editing || busy}
                        onClick={() => void pause(r)}
                      >
                        暂停订阅
                      </button>
                    )}
                    <button
                      type="button"
                      className="text-button"
                      aria-expanded={selected === r.id}
                      onClick={() => setSelected(selected === r.id ? '' : r.id)}
                    >
                      投递历史
                    </button>
                  </div>
                  {selected === r.id && (
                    <History url={url + '/' + r.id + '/history'} onRun={onRun} />
                  )}
                </article>
              ))}
            </>
          )}
        </>
      )}
    </section>
  );
}
