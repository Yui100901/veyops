import { useState } from 'react';
import { formatTime, message, post, useResource } from '../../api';
import { ErrorBanner } from '../../components';
import type { User } from '../../models';

type Row = {
  key: string;
  group: string;
  name: string;
  state: string;
  impact: string;
  paths: string[];
  href: string;
  canVerify?: boolean;
};
const states: Record<string, string> = {
  CONFIGURED: '当前配置',
  DRAFT: '草稿',
  RUNNABLE: '已发布 / 已启用',
  PENDING: '排队或运行',
  HISTORY: '历史',
  DISABLED: '已停用',
};
const results: Record<string, string> = {
  VERIFIED: '已验证',
  FAILED: '验证失败',
  ACCESSIBLE: '仓库可访问',
  UNCONFIRMED: '连通，认证待核查',
};
export function CredentialUsage({ id, user }: { id: string; user: User }) {
  const [history, setHistory] = useState(false),
    [page, setPage] = useState(1),
    [busy, setBusy] = useState(''),
    [error, setError] = useState('');
  const path = '/credentials/' + id + '/usage';
  const data = useResource<{
    items: Row[];
    total: number;
    checks: Record<string, { status: string; checkedAt: number }>;
  }>(path + '?page=' + page + '&history=' + history);
  async function check(key: string) {
    const [kind, target] = key.split('/');
    setBusy(key);
    setError('');
    try {
      await post(path + '/check', { kind, target });
      await data.reload();
    } catch (e) {
      setError(message(e));
    } finally {
      setBusy('');
    }
  }
  return (
    <section aria-label="凭据使用位置">
      <h3>使用位置与轮换影响</h3>
      <p className="field-note">
        {user.role === 'ADMIN'
          ? '按已登记的绑定和执行快照统计。自由脚本中的引用无法核实。'
          : user.role === 'OPERATOR'
            ? '显示活动服务器、仓库及引用它们的项目执行入口。'
            : '显示可见的活动服务器绑定。'}{' '}
        {history &&
          user.role === 'ADMIN' &&
          '按项目展示最近 100 次各类运行和最多 500 条任务目标快照。'}
      </p>
      <div className="workbench-tabs">
        {[false, true].map((h) => (
          <button
            type="button"
            key={String(h)}
            className={h === history ? 'active' : ''}
            onClick={() => {
              setPage(1);
              setHistory(h);
            }}
          >
            {h ? '历史使用' : '当前影响'}
          </button>
        ))}
      </div>
      <ErrorBanner error={error || data.error} retry={data.reload} />
      {data.data?.items.map((r) => (
        <div key={r.key} className="detail-row">
          <div>
            <strong>
              {r.group} · {r.name}
            </strong>{' '}
            <small>{states[r.state] ?? r.state}</small>
            <p>{r.impact}</p>
            <details>
              <summary>引用路径 · {r.paths.length}</summary>
              {r.paths.map((p) => (
                <p key={p}>{p}</p>
              ))}
            </details>
            <a className="text-link" href={r.href}>
              打开使用位置
            </a>
            {user.role === 'ADMIN' && r.canVerify && (
              <>
                <button
                  type="button"
                  className="button secondary small"
                  disabled={!!busy}
                  onClick={() => void check(r.key)}
                >
                  {busy === r.key ? '验证中' : '验证连接'}
                </button>
                <span>
                  {data.data?.checks[r.key]
                    ? results[data.data.checks[r.key].status] +
                      ' · ' +
                      formatTime(data.data.checks[r.key].checkedAt)
                    : '待验证'}
                </span>
              </>
            )}
            {!r.canVerify && r.state !== 'HISTORY' && <small>请在使用位置核查</small>}
          </div>
        </div>
      ))}
      {data.data && !data.data.items.length && <p>此范围内暂无已核实的引用。</p>}
      {data.data && data.data.total > 25 && (
        <div className="row-actions">
          <button type="button" disabled={page === 1} onClick={() => setPage(page - 1)}>
            上一页
          </button>
          第 {page} 页
          <button
            type="button"
            disabled={page * 25 >= data.data.total}
            onClick={() => setPage(page + 1)}
          >
            下一页
          </button>
        </div>
      )}
    </section>
  );
}
