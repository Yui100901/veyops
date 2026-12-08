import { useEffect, useState } from 'react';
import { api, formatTime, message, post, useResource } from '../../../api';
import { Confirm, ErrorBanner, Loading, Section } from '../../../components';
import type { Server, Service, User } from '../../../models';
import { ProtectionSettings } from './ProtectionSettings';
import { CopyTable, JobTable, TaskLink } from './ProtectionRecords';
import {
  jobErrors,
  jobNames,
  type BackupCopy,
  type ProtectionJob,
  type ProtectionSummary,
} from './protection-model';
import './service-data-protection.css';

type RecordTab = 'copies' | 'jobs';
type Page<T> = { items: T[]; page: number; pageSize: number; total: number };

export function ServiceDataProtection({
  projectId,
  service,
  user,
  archived,
  returnHref,
}: {
  projectId: string;
  service: Service;
  user: User;
  archived?: boolean;
  returnHref: string;
}) {
  const base =
    '/projects/' +
    encodeURIComponent(projectId) +
    '/services/' +
    encodeURIComponent(service.id) +
    '/data-protection';
  const summary = useResource<ProtectionSummary>(base);
  const [editing, setEditing] = useState(false);
  const servers = useResource<Server[]>(
    editing || summary.data?.config || summary.data?.jobs.length || summary.data?.copies.length
      ? '/servers'
      : null,
  );
  const name = (id: string) => servers.data?.find((s) => s.id === id)?.name ?? id;
  const [tab, setTab] = useState<RecordTab>('copies');
  const [page, setPage] = useState(1);
  const [confirm, setConfirm] = useState<'cleanup' | BackupCopy>();
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  const [taskId, setTaskId] = useState('');
  const data = summary.data;
  const config = data?.config;
  const active = data?.jobs.some((j) => !j.finishedAt);
  const canRun = user.role !== 'VIEWER' && !archived;
  const recent = data?.[tab] ?? [];
  const readPage = page > 1 || recent.length > 25;
  const copies = useResource<Page<BackupCopy>>(
    readPage && tab === 'copies' ? base + '/copies?page=' + page : null,
  );
  const jobs = useResource<Page<ProtectionJob>>(
    readPage && tab === 'jobs' ? base + '/jobs?page=' + page : null,
  );
  const paged = tab === 'copies' ? copies : jobs;
  const pages = readPage ? Math.max(1, Math.ceil((paged.data?.total ?? 0) / 25)) : 1;

  useEffect(() => {
    if (!active) return;
    const timer = window.setInterval(() => {
      if (!document.hidden) {
        void summary.reload();
        if (readPage) void paged.reload();
      }
    }, 3000);
    return () => clearInterval(timer);
  }, [active, summary.reload, paged.reload, readPage]);

  async function refresh() {
    await Promise.all([summary.reload(), ...(readPage ? [paged.reload()] : [])]);
  }
  async function perform(route: string, pin?: boolean) {
    if (busy) return;
    setBusy(true);
    setError('');
    try {
      if (pin === undefined) {
        const task = await post<{ taskId: string }>(base + route);
        setTaskId(task.taskId);
        setTab('jobs');
        setPage(1);
      } else {
        await api(base + route, { method: 'PATCH', body: JSON.stringify({ pinned: pin }) });
      }
      setConfirm(undefined);
      await refresh();
    } catch (err) {
      setError(message(err));
    } finally {
      setBusy(false);
    }
  }
  const latest = data?.latestVerification;
  const failed = data?.jobs[0]?.errorCode ? data.jobs[0] : undefined;
  return (
    <div className="service-data-protection">
      <a className="back-link" href={returnHref}>
        ← 返回{service.name}
      </a>
      <Section
        title="数据保护"
        subtitle={service.name + ' · PostgreSQL'}
        body="compact"
        action={
          <div className="workbench-actions">
            {config && canRun && (
              <button
                type="button"
                disabled={busy}
                className="button primary small"
                onClick={() => void perform('/backups')}
              >
                立即备份
              </button>
            )}
            {data && user.role === 'ADMIN' && !archived && (
              <button
                type="button"
                className="button secondary small"
                onClick={() => setEditing(true)}
              >
                {config ? '保护设置' : '配置数据保护'}
              </button>
            )}
          </div>
        }
      >
        <ErrorBanner error={summary.error} retry={summary.reload} />
        <ErrorBanner error={servers.error} retry={servers.reload} />
        {!confirm && <ErrorBanner error={error} />}
        {summary.loading ? (
          <Loading />
        ) : (
          data && (
            <>
              <div className="protection-metrics">
                <div>
                  <h3>最近成功备份</h3>
                  <strong>
                    {data.latestBackup ? formatTime(data.latestBackup.createdAt) : '尚无成功备份'}
                  </strong>
                  {data.latestBackup && (
                    <small>
                      {data.latestBackup.sourceDatabase} · {name(data.latestBackup.storageServerId)}{' '}
                      · <TaskLink id={data.latestBackup.taskId} />
                    </small>
                  )}
                </div>
                <div>
                  <h3>最近成功恢复演练</h3>
                  <strong>{latest ? formatTime(latest.finishedAt) : '尚未验证恢复'}</strong>
                  {latest && (
                    <small>
                      副本 <code>{latest.copyId}</code> · <TaskLink id={latest.taskId} />
                    </small>
                  )}
                </div>
              </div>
              {config ? (
                <dl className="protection-summary">
                  <div>
                    <dt>源数据库</dt>
                    <dd>
                      {name(config.source.serverId)} · {config.source.database}
                    </dd>
                  </div>
                  <div>
                    <dt>异机存放</dt>
                    <dd>
                      {name(config.storage.serverId)} · <code>{config.storage.directory}</code>
                    </dd>
                  </div>
                  <div>
                    <dt>备份计划</dt>
                    <dd>
                      {config.cron ? config.cron + ' · ' + config.timeZone : '手动备份'}
                      {config.nextAt && <small>下次 {formatTime(config.nextAt)}</small>}
                    </dd>
                  </div>
                  <div>
                    <dt>保留期</dt>
                    <dd>{config.retentionDays} 天</dd>
                  </div>
                  <div>
                    <dt>验证目标</dt>
                    <dd>
                      {config.validation
                        ? name(config.validation.serverId) + ' · ' + config.validation.database
                        : '尚未配置'}
                    </dd>
                  </div>
                </dl>
              ) : (
                <p className="field-note">此服务尚未配置 PostgreSQL 数据保护。</p>
              )}
              {failed && (
                <p className="protection-notice" role="status">
                  最近一次{jobNames[failed.kind]}失败 ·{' '}
                  {jobErrors[failed.errorCode!] ?? failed.errorCode} ·{' '}
                  <TaskLink id={failed.taskId} />
                </p>
              )}
              {taskId && (
                <p className="protection-notice" role="status">
                  任务已提交 · <TaskLink id={taskId} />
                </p>
              )}
            </>
          )
        )}
      </Section>
      {data && (config || data.jobs.length > 0 || data.copies.length > 0) && (
        <Section
          title="副本与任务"
          body="compact"
          action={
            <div className="workbench-actions">
              <button className="button secondary small" onClick={() => void refresh()}>
                刷新
              </button>
              {config && canRun && (
                <button
                  className="button secondary small"
                  disabled={busy}
                  onClick={() => {
                    setError('');
                    setConfirm('cleanup');
                  }}
                >
                  清理过期副本
                </button>
              )}
            </div>
          }
        >
          <nav className="resource-section-switcher" aria-label="数据保护记录">
            {(['copies', 'jobs'] as const).map((k) => (
              <button
                key={k}
                type="button"
                className={'button secondary small' + (tab === k ? ' active' : '')}
                aria-pressed={k === tab}
                onClick={() => {
                  setTab(k);
                  setPage(1);
                }}
              >
                {k === 'copies' ? '备份副本' : '任务记录'}
              </button>
            ))}
          </nav>
          <ErrorBanner error={paged.error} retry={paged.reload} />
          {readPage && !paged.error && (paged.loading || paged.data?.page !== page) ? (
            <Loading />
          ) : tab === 'copies' ? (
            <CopyTable
              rows={readPage ? (copies.data?.items ?? []) : data.copies}
              name={name}
              disabled={busy}
              change={
                canRun ? (c) => void perform('/copies/' + c.id + '/pin', !c.pinned) : undefined
              }
              verify={
                canRun && config?.validation
                  ? (c) => {
                      setError('');
                      setConfirm(c);
                    }
                  : undefined
              }
            />
          ) : (
            <JobTable rows={readPage ? (jobs.data?.items ?? []) : data.jobs} name={name} />
          )}
          {pages > 1 && (
            <nav className="protection-pages" aria-label="数据保护分页">
              <button
                type="button"
                className="button secondary small"
                disabled={page <= 1}
                onClick={() => setPage(page - 1)}
              >
                上一页
              </button>
              <span>
                第 {page} / {pages} 页
              </span>
              <button
                type="button"
                className="button secondary small"
                disabled={page >= pages}
                onClick={() => setPage(page + 1)}
              >
                下一页
              </button>
            </nav>
          )}
        </Section>
      )}
      {editing && data && (
        <ProtectionSettings
          initial={data.config}
          servers={servers.data ?? []}
          base={base}
          onClose={() => setEditing(false)}
          onSaved={() => {
            setEditing(false);
            setError('');
            void refresh();
          }}
        />
      )}
      {confirm && config && (confirm === 'cleanup' || config.validation) && (
        <Confirm
          title={confirm === 'cleanup' ? '清理过期副本' : '恢复演练'}
          description={
            confirm === 'cleanup'
              ? '按 ' +
                config.retentionDays +
                ' 天保留期清理过期副本。最近一次成功存放的副本、最近验证成功且仍有存放记录的副本，以及已固定或正在演练的副本会保留。'
              : '将副本 ' +
                confirm.id +
                ' 恢复到 ' +
                name(config.validation!.serverId) +
                ' 上的临时空库并执行只读核验。'
          }
          busy={busy}
          error={error}
          destructive={confirm === 'cleanup'}
          label={confirm === 'cleanup' ? '确认清理' : '开始演练'}
          onClose={() => {
            setError('');
            setConfirm(undefined);
          }}
          onConfirm={() =>
            void perform(confirm === 'cleanup' ? '/cleanup' : '/copies/' + confirm.id + '/verify')
          }
        />
      )}
    </div>
  );
}
