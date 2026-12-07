import { FileClock } from 'lucide-react';
import { useRef, useState, type FormEvent } from 'react';
import { formatTime, useResource } from '../../api';
import {
  Empty,
  ErrorBanner,
  Field,
  Loading,
  PageHeader,
  RefreshButton,
  Section,
} from '../../components';
import type { Audit } from '../../models';
import './audit.css';

const textFilters = [
  { name: 'action', label: '操作', placeholder: '例如 server.delete' },
  { name: 'resourceType', label: '资源类型', placeholder: '例如 server' },
  { name: 'resourceId', label: '资源标识', placeholder: '全部或部分 ID' },
  { name: 'actor', label: '操作者', placeholder: '用户名或 ID' },
] as const;

type AuditPageResult = {
  items: (Audit & { actorName: string | null })[];
  nextCursor: string | null;
};

function dayBoundary(date: string, followingDay = false) {
  const boundary = new Date(date + 'T00:00:00');
  if (followingDay) boundary.setDate(boundary.getDate() + 1);
  return String(boundary.getTime());
}

export function AuditPage() {
  const [query, setQuery] = useState('');
  const [actorType, setActorType] = useState('');
  const [startDate, setStartDate] = useState('');
  const [endDate, setEndDate] = useState('');
  const [cursors, setCursors] = useState<string[]>([]);
  const results = useRef<HTMLDivElement>(null);
  const params = new URLSearchParams(query);
  const cursor = cursors.at(-1);
  if (cursor) params.set('cursor', cursor);
  const resource = useResource<AuditPageResult>(
    '/audit/records' + (params.size ? '?' + params : ''),
  );
  function showFirstPage(next: string) {
    if (next === query && !cursor) void resource.reload();
    setQuery(next);
    setCursors([]);
  }
  function apply(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    const data = new FormData(event.currentTarget);
    const next = new URLSearchParams();
    for (const { name } of textFilters) {
      const value = String(data.get(name) ?? '').trim();
      if (value) next.set(name, value);
    }
    if (actorType) next.set('actorType', actorType);
    if (startDate) next.set('from', dayBoundary(startDate));
    if (endDate) next.set('to', dayBoundary(endDate, true));
    showFirstPage(next.toString());
  }
  function reset() {
    setActorType('');
    setStartDate('');
    setEndDate('');
    showFirstPage('');
  }
  function turnPage(next?: string) {
    setCursors((previous) => (next ? [...previous, next] : previous.slice(0, -1)));
    results.current?.scrollIntoView({ block: 'start' });
    results.current?.focus({ preventScroll: true });
  }
  return (
    <>
      <PageHeader
        eyebrow="TRACEABILITY"
        title="操作审计"
        description="记录资源变更和执行行为，让关键操作可以追溯。"
        action={<RefreshButton onClick={resource.reload} />}
      />
      <ErrorBanner error={resource.error} retry={resource.reload} />
      <Section title="审计记录" subtitle="按最近操作时间排序" className="audit-records">
        <form
          className="workbench-filterbar audit-filters"
          aria-label="筛选审计记录"
          onSubmit={apply}
          onReset={reset}
        >
          {textFilters.map(({ name, label, placeholder }) => (
            <Field key={name} label={label}>
              <input
                type="search"
                name={name}
                placeholder={placeholder}
                maxLength={160}
                disabled={name === 'actor' && actorType === 'SYSTEM'}
              />
            </Field>
          ))}
          <Field label="操作来源">
            <select value={actorType} onChange={(event) => setActorType(event.target.value)}>
              <option value="">全部</option>
              <option value="USER">用户</option>
              <option value="SYSTEM">系统</option>
            </select>
          </Field>
          <Field label="开始日期">
            <input
              type="date"
              value={startDate}
              max={endDate || undefined}
              onChange={(event) => setStartDate(event.target.value)}
            />
          </Field>
          <Field label="结束日期">
            <input
              type="date"
              value={endDate}
              min={startDate || undefined}
              onChange={(event) => setEndDate(event.target.value)}
            />
          </Field>
          <div className="workbench-actions">
            <button className="button primary small" type="submit">
              应用筛选
            </button>
            <button className="button secondary small" type="reset">
              重置
            </button>
          </div>
        </form>
        <div ref={results} tabIndex={-1} role="region" aria-label="审计筛选结果">
          {resource.loading ? (
            <Loading />
          ) : !resource.data ? null : !resource.data.items.length ? (
            <Empty
              icon={<FileClock size={25} />}
              title={query ? '没有符合条件的审计记录' : '暂无审计记录'}
              description={
                query ? '调整筛选条件或点击重置。' : '资源创建、变更与命令执行等操作会记录在这里。'
              }
            />
          ) : (
            <div className="table-scroll">
              <table>
                <thead>
                  <tr>
                    <th>操作</th>
                    <th>资源类型</th>
                    <th>资源标识</th>
                    <th>操作者</th>
                    <th>发生时间</th>
                  </tr>
                </thead>
                <tbody>
                  {resource.data.items.map((item) => (
                    <tr key={item.id}>
                      <td>
                        <span className="table-name">
                          <span className="tiny-icon">
                            <FileClock size={15} />
                          </span>
                          {item.action}
                        </span>
                      </td>
                      <td>
                        <span className="tag">{item.resourceType || '—'}</span>
                      </td>
                      <td className="mono muted truncate" title={item.resourceId}>
                        {item.resourceId || '—'}
                      </td>
                      <td className="mono muted truncate" title={item.actorId}>
                        {item.actorName || item.actorId || '系统'}
                      </td>
                      <td className="muted nowrap">{formatTime(item.createdAt)}</td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          )}
        </div>
        {(cursor || resource.data?.nextCursor) && (
          <nav className="workbench-actions audit-pagination" aria-label="审计记录分页">
            <button
              className="button secondary small"
              type="button"
              disabled={!cursor || resource.loading}
              onClick={() => turnPage()}
            >
              上一页
            </button>
            <span aria-live="polite">第 {cursors.length + 1} 页</span>
            <button
              className="button secondary small"
              type="button"
              disabled={!resource.data?.nextCursor || resource.loading}
              onClick={() => {
                if (resource.data?.nextCursor) turnPage(resource.data.nextCursor);
              }}
            >
              下一页
            </button>
          </nav>
        )}
      </Section>
    </>
  );
}
