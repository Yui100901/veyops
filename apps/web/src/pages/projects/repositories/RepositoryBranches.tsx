import { useCallback, useEffect, useRef, useState } from 'react';
import { RefreshCw } from 'lucide-react';
import { message, post, useResource } from '../../../api';
import { ErrorBanner } from '../../../components';
import type { Repository } from '../../../models';

interface RepositoryBranch {
  name: string;
  sha: string;
}
interface RepositoryBranches {
  defaultBranch: string | null;
  branches: RepositoryBranch[];
  syncedAt: number | null;
  error: string | null;
  status: Repository['branchSyncStatus'];
}
export function repositoryBranchLabel(repository: Repository) {
  if (repository.branchSyncStatus === 'PENDING') return '待同步';
  if (repository.branchSyncStatus === 'ERROR') return '同步失败';
  const head = repository.defaultBranch || `${repository.branchCount} 个分支`;
  return repository.branchSyncStatus === 'STALE' ? `${head} · 已过期` : head;
}

const dateFormat = new Intl.DateTimeFormat('zh-CN', { dateStyle: 'medium', timeStyle: 'short' });

const pendingRefreshes = new Map<string, Promise<RepositoryBranches>>();

function refreshBranchCache(path: string) {
  const pending = pendingRefreshes.get(path);
  if (pending) return pending;
  const request = post<RepositoryBranches>(`${path}/branch-cache/refresh`).finally(() => {
    pendingRefreshes.delete(path);
  });
  pendingRefreshes.set(path, request);
  return request;
}

export function useRepositoryBranches(path: string | null, onSynced?: () => void) {
  const branches = useResource<RepositoryBranches>(path ? `${path}/branch-cache` : null);
  const [syncingPath, setSyncingPath] = useState<string | null>(null);
  const [snapshot, setSnapshot] = useState<{
    path: string;
    data?: RepositoryBranches;
    error?: string;
  }>();
  const activeRequest = useRef<{ path: string } | undefined>(undefined);
  const lastAttempt = useRef<{ path: string; finishedAt: number } | undefined>(undefined);
  useEffect(() => {
    setSyncingPath(null);
    return () => {
      activeRequest.current = undefined;
      lastAttempt.current = undefined;
    };
  }, [path]);
  const refresh = useCallback(
    async (minimumInterval = 0) => {
      if (
        !path ||
        activeRequest.current?.path === path ||
        (lastAttempt.current?.path === path &&
          Date.now() - lastAttempt.current.finishedAt < minimumInterval)
      )
        return;
      const request = { path };
      activeRequest.current = request;
      setSyncingPath(path);
      setSnapshot((previous) => ({
        path,
        data: previous?.path === path ? previous.data : undefined,
      }));
      try {
        const data = await refreshBranchCache(path);
        if (activeRequest.current !== request) return;
        setSnapshot({ path, data });
        onSynced?.();
      } catch (err) {
        if (activeRequest.current === request)
          setSnapshot((previous) => ({ path, data: previous?.data, error: message(err) }));
      } finally {
        if (activeRequest.current === request) {
          activeRequest.current = undefined;
          lastAttempt.current = { path, finishedAt: Date.now() };
          setSyncingPath(null);
        }
      }
    },
    [path, onSynced],
  );
  const result = snapshot?.path === path ? snapshot : undefined;
  return {
    ...branches,
    data: result?.data ?? branches.data,
    error: result?.data ? '' : branches.error,
    loading: !result?.data && branches.loading,
    refresh,
    syncing: Boolean(path && syncingPath === path),
    syncError: result?.error ?? '',
  };
}

export function BranchSyncControls({
  branches,
}: {
  branches: ReturnType<typeof useRepositoryBranches>;
}) {
  const { syncError, syncing, refresh } = branches;
  return (
    <>
      <ErrorBanner error={branches.error} retry={branches.reload} />
      <ErrorBanner error={syncError || branches.data?.error || ''} />
      {branches.data && (
        <div className="repository-detail-actions">
          <span className="field-note">
            {branches.data.syncedAt
              ? `上次成功同步 ${dateFormat.format(new Date(branches.data.syncedAt))}`
              : '尚无已同步的分支'}
            {branches.data.status === 'STALE' && ' · 已过期，请刷新'}
          </span>
          <button
            className="button secondary small"
            type="button"
            disabled={syncing}
            onClick={() => void refresh()}
          >
            <RefreshCw size={14} />
            {syncing ? '正在同步…' : '刷新分支'}
          </button>
        </div>
      )}
    </>
  );
}
