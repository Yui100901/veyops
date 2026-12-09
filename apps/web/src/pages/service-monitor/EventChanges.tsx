import { useState } from 'react';
import { formatTime, useResource } from '../../api';
import { ErrorBanner, Loading } from '../../components';
type Item = {
  key: string;
  kind: string;
  relation: string;
  at: number;
  started: number;
  finished: number | null;
  origin: string;
  actor: string | null;
  target: string;
  status: string;
  href: string;
  evidence: { id: string; action: string; at: number }[];
};
const kinds: Record<string, string> = {
  START: '启动实例',
  STOP: '停止实例',
  RESTART: '重启实例',
  RENAME: '重命名容器',
  REMOVE: '删除已停止容器',
  DEPLOY: '部署',
  ROLLBACK: '回滚',
  COMMAND: '命令执行',
  OPERATION_PLAN: '运维方案',
  CONFIG_APPLY: '配置应用',
  CONFIG_RESTORE: '配置恢复',
  FLOW: '处置执行流',
};
const relations: Record<string, string> = {
  INSTANCE: '告警实例',
  SERVICE: '本服务',
  HOST: '仅同一主机',
  RESPONSE: '显式告警处置',
};
const origins: Record<string, string> = {
  USER: '人工',
  MANUAL: '手动',
  SCHEDULED: '定时作业',
  CRON: '定时触发',
  WEBHOOK: 'Webhook',
  SYSTEM: '系统',
  UPSTREAM: '上游执行流触发',
  FLOW_CALL: '执行流调用',
  API: 'API 触发',
  CHAIN: '关联触发',
};
export function EventChanges({ id, hostAllowed }: { id: string; hostAllowed: boolean }) {
  const [minutes, setMinutes] = useState(30),
    [host, setHost] = useState(false),
    [pages, setPages] = useState<string[]>(['']);
  const query = new URLSearchParams({ minutes: String(minutes), scope: host ? 'host' : 'service' });
  const cursor = pages.at(-1);
  if (cursor) query.set('cursor', cursor);
  const result = useResource<{
    items: Item[];
    from: number;
    to: number;
    nextCursor: string | null;
  }>('/service-monitor-events/' + id + '/changes?' + query);
  return (
    <section aria-label="附近变更">
      <h3>附近变更</h3>
      <div className="workbench-actions">
        <label>
          告警前后{' '}
          <select
            value={minutes}
            onChange={(e) => {
              setPages(['']);
              setMinutes(Number(e.target.value));
            }}
          >
            {[10, 30, 120, 1440].map((n) => (
              <option key={n} value={n}>
                {n} 分钟
              </option>
            ))}
          </select>
        </label>
        {hostAllowed && (
          <label className="checkbox-row">
            <input
              type="checkbox"
              checked={host}
              onChange={(e) => {
                setPages(['']);
                setHost(e.target.checked);
              }}
            />
            包含仅同主机的变更
          </label>
        )}
      </div>
      <p className="field-note">
        按已记录的执行时间和资源标识关联。缺少标识的历史操作可能仅在主机范围可见；时间相近不代表因果关系。
      </p>
      <ErrorBanner error={result.error} retry={result.reload} />
      {result.loading && <Loading />}
      {result.data && (
        <>
          <p>
            {formatTime(result.data.from)} 至 {formatTime(result.data.to)}
          </p>
          {result.data.items.map((r) => (
            <div className="detail-row" key={r.key}>
              <div>
                <strong>
                  {formatTime(r.at)} · {kinds[r.kind] ?? r.kind}
                </strong>{' '}
                <span className="tag">{relations[r.relation]}</span>
                <p>
                  {r.target} · {r.status} · {origins[r.origin] ?? r.origin}{' '}
                  {r.actor ?? '操作者未知'}
                </p>
                <details>
                  <summary>执行时间与证据</summary>
                  <p>
                    {formatTime(r.started)} 起
                    {r.finished ? '，完成于 ' + formatTime(r.finished) : '，未记录完成时间'}
                  </p>
                  {r.evidence.map((a) => (
                    <p key={a.id}>
                      {formatTime(a.at)} · {a.action}
                    </p>
                  ))}
                </details>
                <a href={r.href}>打开原记录</a>
              </div>
            </div>
          ))}
          {!result.data.items.length && <p>此范围内没有已关联的变更。</p>}
          <div className="row-actions">
            {pages.length > 1 && (
              <button type="button" onClick={() => setPages(pages.slice(0, -1))}>
                上一页
              </button>
            )}
            {result.data.nextCursor && (
              <button type="button" onClick={() => setPages([...pages, result.data!.nextCursor!])}>
                下一页
              </button>
            )}
          </div>
        </>
      )}
    </section>
  );
}
