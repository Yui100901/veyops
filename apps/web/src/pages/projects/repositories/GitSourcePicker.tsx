import { useState } from 'react';
import { api, ApiError, formatTime, message, post, useResource } from '../../../api';
import { ErrorBanner, Field } from '../../../components';
import type { Repository, User } from '../../../models';

export interface GitSource {
  id: string;
  name: string;
  provider: 'GITEA' | 'GITLAB' | 'GITHUB';
  instance: string;
  account: string;
  state: 'NEW' | 'SYNCING' | 'READY' | 'PARTIAL' | 'DENIED' | 'DISABLED';
  lastSuccess: number | null;
  credentialId?: string | null;
  sharePrivate?: boolean;
  enabled?: boolean;
}
export const sourceStates: Record<GitSource['state'], string> = {
  NEW: '待同步',
  SYNCING: '同步中',
  READY: '已同步',
  PARTIAL: '同步未完成',
  DENIED: '凭据失效或无权访问',
  DISABLED: '已停用',
};
interface Entry {
  remoteId: string;
  fullPath: string;
  name: string;
  description: string;
  cloneUrl: string;
  webUrl: string;
  defaultBranch: string | null;
  archived: boolean;
  visibility: string;
  projectRepositoryId: string | null;
  candidates: { id: string; name: string }[];
}
type Picked = { row: Entry; existingRepositoryId?: string };
type Props = {
  projectId: string;
  role: User['role'];
  single: boolean;
  busy: boolean;
  setBusy: (busy: boolean) => void;
  onSaved: (rows: Repository[]) => void | Promise<void>;
  onClose: () => void;
};
export function GitSourcePicker(props: Props) {
  const sources = useResource<GitSource[]>('/git-sources');
  const [chosen, setChosen] = useState('');
  const available = sources.data?.filter((s) => s.enabled !== false) ?? [];
  const source = available.find((s) => s.id === chosen) ?? available[0];
  return (
    <>
      <Field label="Git 来源">
        <select
          value={source?.id ?? ''}
          disabled={props.busy || !source}
          onChange={(e) => setChosen(e.target.value)}
        >
          {!source && <option value="">暂无可用来源</option>}
          {available.map((s) => (
            <option key={s.id} value={s.id}>
              {s.name} · {s.instance}
            </option>
          ))}
        </select>
      </Field>
      <ErrorBanner error={sources.error} retry={sources.reload} />
      {!source && !sources.loading && (
        <p>可手动填写仓库地址，或请管理员在系统设置中添加 Git 来源。</p>
      )}
      {source && (
        <>
          <p className="field-note">
            {source.account
              ? '指定账号 ' + source.account + ' 名下的可见仓库'
              : '当前认证账号有权访问的仓库'}{' '}
            · {sourceStates[source.state]}
            {source.lastSuccess ? ' · 上次成功 ' + formatTime(source.lastSuccess) : ''}
          </p>
          {source.state === 'READY' ? (
            <PickerResults key={source.id} {...props} source={source} />
          ) : (
            <button type="button" className="button secondary small" onClick={sources.reload}>
              重新读取来源状态
            </button>
          )}
        </>
      )}
    </>
  );
}
function PickerResults({
  projectId,
  source,
  single,
  busy,
  setBusy,
  onSaved,
  onClose,
  role,
}: Props & { source: GitSource }) {
  const [q, setQ] = useState(''),
    [offset, setOffset] = useState(0);
  const [picked, setPicked] = useState<Picked[]>([]),
    [error, setError] = useState('');
  const [credentialId, setCredentialId] = useState('');
  const credentials = useResource<{ id: string; name: string; status: string; type: string }[]>(
    role === 'ADMIN' ? '/credentials' : null,
  );
  const base = '/projects/' + projectId + '/git-sources/' + source.id + '/repositories';
  const page = useResource<{ items: Entry[]; next: number | null }>(
    base + '?' + new URLSearchParams({ q, offset: String(offset) }),
  );
  function choose(row: Entry) {
    setPicked((prev) =>
      prev.some((p) => p.row.remoteId === row.remoteId)
        ? prev.filter((p) => p.row.remoteId !== row.remoteId)
        : single
          ? [{ row }]
          : [...prev, { row }],
    );
  }
  async function save() {
    if (busy || !picked.length) return;
    setBusy(true);
    setError('');
    try {
      const rows = await post<Repository[]>(base, {
        selections: picked.map(({ row, existingRepositoryId }) => ({
          remoteId: row.remoteId,
          existingRepositoryId,
        })),
        ...(credentialId && { credentialId }),
      });
      await onSaved(rows);
    } catch (e) {
      if (e instanceof ApiError && e.status === 409) {
        try {
          const ids = picked.map(({ row }) => row.remoteId).join(',');
          const latest = await api<{ items: Entry[] }>(base + '?' + new URLSearchParams({ ids }));
          const byId = new Map(latest.items.map((row) => [row.remoteId, row]));
          setPicked(
            picked.flatMap((selection) => {
              const row = byId.get(selection.row.remoteId);
              if (!row) return [];
              const choice = row.candidates.find((c) => c.id === selection.existingRepositoryId);
              return [{ row, existingRepositoryId: choice?.id }];
            }),
          );
          const removed = picked.length - latest.items.length;
          setError(
            removed ? '已移除 ' + removed + ' 个不可见的仓库，请核对剩余选择。' : message(e),
          );
        } catch (refreshError) {
          setPicked([]);
          setError(message(refreshError));
        }
      } else {
        setError(message(e));
      }
      await page.reload();
    } finally {
      setBusy(false);
    }
  }
  const ambiguous = picked.filter((p) => p.row.candidates.length > 1);
  return (
    <div className="graph-fields">
      <Field label="搜索名称或完整路径">
        <input
          type="search"
          value={q}
          disabled={busy}
          maxLength={256}
          onChange={(e) => {
            setQ(e.target.value);
            setOffset(0);
          }}
        />
      </Field>
      <ErrorBanner error={page.error || error} retry={page.reload} />
      {!page.error &&
        page.data?.items.map((row) => {
          const checked = picked.some((p) => p.row.remoteId === row.remoteId);
          return (
            <label key={row.remoteId} className="checkbox-row">
              <input
                type={single ? 'radio' : 'checkbox'}
                name={single ? 'git-source-repository' : undefined}
                checked={checked}
                disabled={busy || (!single && !checked && picked.length >= 25)}
                onChange={() => choose(row)}
              />
              <span>
                <strong>{row.fullPath}</strong> · {row.visibility}
                {row.projectRepositoryId ? ' · 已添加' : ''}
                {row.archived ? ' · 已归档' : ''}
                {row.defaultBranch ? ' · ' + row.defaultBranch : ''}
                {row.description && <small className="field-note"> {row.description}</small>}
              </span>
            </label>
          );
        })}
      {!page.error && page.data?.items.length === 0 && (
        <p>{q ? '没有匹配的仓库' : '该来源没有当前角色可见的仓库'}</p>
      )}
      {(offset > 0 || page.data?.next != null) && (
        <div className="workbench-actions">
          <button
            type="button"
            disabled={busy || offset === 0}
            onClick={() => setOffset(Math.max(0, offset - 50))}
          >
            上一页
          </button>
          <button
            type="button"
            disabled={busy || page.data?.next == null}
            onClick={() => setOffset(page.data!.next!)}
          >
            下一页
          </button>
        </div>
      )}
      {!page.error &&
        ambiguous.map(({ row, existingRepositoryId }) => (
          <Field key={row.remoteId} label={row.fullPath + ' 有多个相同地址，请确认项目仓库'}>
            <select
              disabled={busy}
              value={existingRepositoryId ?? ''}
              onChange={(e) =>
                setPicked((values) =>
                  values.map((p) =>
                    p.row.remoteId === row.remoteId
                      ? { ...p, existingRepositoryId: e.target.value }
                      : p,
                  ),
                )
              }
            >
              <option value="">请选择</option>
              {row.candidates.map((c) => (
                <option key={c.id} value={c.id}>
                  {c.name} · {c.id.slice(0, 8)}
                </option>
              ))}
            </select>
          </Field>
        ))}
      {role === 'ADMIN' && (
        <Field label="新加入仓库的检出凭据" hint="已有项目仓库保留原凭据。">
          <select
            disabled={busy}
            value={credentialId}
            onChange={(e) => setCredentialId(e.target.value)}
          >
            <option value="">不绑定</option>
            {credentials.data
              ?.filter(
                (c) => c.status === 'ACTIVE' && ['GIT_TOKEN', 'GIT_PASSWORD'].includes(c.type),
              )
              .map((c) => (
                <option key={c.id} value={c.id}>
                  {c.name}
                </option>
              ))}
          </select>
        </Field>
      )}
      <div className="workbench-actions">
        <button
          type="button"
          className="button primary"
          disabled={
            busy || !!page.error || !picked.length || ambiguous.some((p) => !p.existingRepositoryId)
          }
          onClick={save}
        >
          {busy ? '正在加入…' : single ? '加入项目并选用' : '加入项目（' + picked.length + '）'}
        </button>
        {!single && picked.length > 0 && (
          <button
            type="button"
            className="button secondary"
            disabled={busy}
            onClick={() => setPicked([])}
          >
            清空选择
          </button>
        )}
        <button type="button" className="button secondary" disabled={busy} onClick={onClose}>
          取消
        </button>
      </div>
    </div>
  );
}
