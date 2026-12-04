import { useRef, useState } from 'react';
import { ChevronDown, ChevronRight, RefreshCw } from 'lucide-react';
import { message } from '../../../api';
import { ErrorBanner } from '../../../components';
import type { Repository } from '../../../models';
import { refreshBranchCache } from './RepositoryBranches';
import './repository-card-refs.css';

export function RepositoryCardRefs({
  projectId,
  repository,
  canSync,
  reload,
}: {
  projectId: string;
  repository: Repository;
  canSync: boolean;
  reload: () => Promise<void>;
}) {
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  const attempted = useRef(false);
  const [expanded, setExpanded] = useState<string[]>([]);
  const { branchNames, tagNames, branchSyncStatus } = repository;
  async function sync() {
    setBusy(true);
    setError('');
    try {
      const snapshot = await refreshBranchCache(
        `/projects/${projectId}/repositories/${repository.id}`,
      );
      await reload();
      setError(snapshot.error || '');
    } catch (err) {
      setError(message(err));
    } finally {
      setBusy(false);
    }
  }
  const lists = [
    {
      key: 'branches',
      label: '分支',
      names: branchNames,
      count: branchNames ? repository.branchCount : null,
    },
    { key: 'tags', label: '标签', names: tagNames, count: repository.tagCount },
  ];
  return (
    <div className="repository-card-refs">
      <div className="repository-card-refs-toolbar">
        <span>
          默认分支 <bdi>{repository.defaultBranch ?? (branchNames ? '无' : '待同步')}</bdi>
        </span>
        {lists.map(({ key, label, count }) => {
          const open = expanded.includes(key);
          const Icon = open ? ChevronDown : ChevronRight;
          return (
            <button
              className="button secondary small"
              type="button"
              key={key}
              aria-expanded={open}
              aria-controls={`repo-${repository.id}-${key}`}
              onClick={() => {
                setExpanded((old) => (open ? old.filter((value) => value !== key) : [...old, key]));
                if (
                  !open &&
                  canSync &&
                  !attempted.current &&
                  !busy &&
                  branchSyncStatus !== 'CURRENT'
                ) {
                  attempted.current = true;
                  void sync();
                }
              }}
            >
              <Icon size={14} aria-hidden="true" />
              {label} {count ?? '—'}
            </button>
          );
        })}
        {branchSyncStatus !== 'CURRENT' && (
          <span className="field-note">
            {{ PENDING: '待同步', ERROR: '同步失败', STALE: '缓存待刷新' }[branchSyncStatus]}
          </span>
        )}
        {canSync && (
          <button
            type="button"
            className="button secondary small"
            disabled={busy}
            onClick={() => void sync()}
          >
            <RefreshCw size={14} aria-hidden="true" />
            {busy ? '正在同步…' : '同步分支与标签'}
          </button>
        )}
      </div>
      {lists.map(({ key, label, names }) => (
        <div
          key={key}
          id={`repo-${repository.id}-${key}`}
          className="repository-card-ref-list"
          hidden={!expanded.includes(key)}
        >
          <h4>{label}</h4>
          {names?.length ? (
            <ul aria-label={label}>
              {names.map((name) => (
                <li className="tag" key={name}>
                  {name}
                </li>
              ))}
            </ul>
          ) : (
            <span className="field-note">{names ? `暂无${label}` : `${label}尚未同步`}</span>
          )}
        </div>
      ))}
      <ErrorBanner error={error} />
    </div>
  );
}
