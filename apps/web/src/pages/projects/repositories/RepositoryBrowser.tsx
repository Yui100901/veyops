import { useState, type ReactNode } from 'react';
import {
  Check,
  CircleCheck,
  Copy,
  GitBranch,
  GitCommitHorizontal,
  RefreshCw,
  Wifi,
} from 'lucide-react';
import { api, message, useResource } from '../../../api';
import { Empty, ErrorBanner, Field, Loading } from '../../../components';
import { InlineEditor } from '../../../InlineEditor';
import type { Repository, User } from '../../../models';
import {
  projectGraphPath,
  projectResourcePath,
  type GraphResourceReturn,
} from '../project-workspace-route';

import { BranchSyncControls, useRepositoryBranches } from './RepositoryBranches';
export interface RepositoryCommit {
  sha: string;
  subject: string;
  authoredAt: string;
  authorName: string;
}

const dateFormat = new Intl.DateTimeFormat('zh-CN', { dateStyle: 'medium', timeStyle: 'short' });
function commitDate(value: string) {
  const date = new Date(value);
  return Number.isNaN(date.valueOf()) ? '' : dateFormat.format(date);
}

function repositoryPath(projectId: string, repositoryId: string) {
  return `/projects/${encodeURIComponent(projectId)}/repositories/${encodeURIComponent(repositoryId)}`;
}

export function RepositoryBrowser({
  projectId,
  repository,
  onSelect,
  selectedSha,
  onSynced,
}: {
  projectId: string;
  repository: Repository;
  onSelect?: (commit: RepositoryCommit, branch: string) => void;
  selectedSha?: string;
  onSynced?: () => void;
}) {
  const path = repositoryPath(projectId, repository.id);
  const branches = useRepositoryBranches(path, onSynced);
  const [chosenBranch, setChosenBranch] = useState('');
  const names = branches.data?.branches ?? [];
  const branch =
    names.find((item) => item.name === chosenBranch)?.name ||
    names.find((item) => item.name === branches.data?.defaultBranch)?.name ||
    names.find((item) => item.name === repository.defaultBranch)?.name ||
    names[0]?.name;

  if (branches.loading) return <Loading />;
  return (
    <div className="repository-browser">
      <BranchSyncControls branches={branches} />
      {branches.data?.syncedAt && !names.length && (
        <Empty
          icon={<GitBranch size={25} />}
          title="仓库暂无分支"
          description="推送首次提交后，刷新分支列表即可查看。"
        />
      )}
      {branch && (
        <>
          <div className="repository-browser-controls">
            <Field label="分支">
              <select value={branch} onChange={(event) => setChosenBranch(event.target.value)}>
                {names.map((item) => (
                  <option key={item.name} value={item.name}>
                    {item.name}
                    {item.name === branches.data?.defaultBranch ? '（默认）' : ''}
                  </option>
                ))}
              </select>
            </Field>
          </div>
          <RepositoryCommits
            key={`${branch}:${names.find((item) => item.name === branch)?.sha}`}
            path={path}
            branch={branch}
            onSelect={onSelect}
            selectedSha={selectedSha}
          />
        </>
      )}
    </div>
  );
}

function RepositoryCommits({
  path,
  branch,
  onSelect,
  selectedSha,
}: {
  path: string;
  branch: string;
  onSelect?: (commit: RepositoryCommit, branch: string) => void;
  selectedSha?: string;
}) {
  const commits = useResource<{ commits: RepositoryCommit[] }>(
    `${path}/commits?branch=${encodeURIComponent(branch)}&limit=20`,
  );
  const [notice, setNotice] = useState('');
  async function copy(sha: string) {
    try {
      await navigator.clipboard.writeText(sha);
      setNotice(`已复制 ${sha.slice(0, 12)} 的完整 SHA。`);
    } catch {
      setNotice('请选中文本并手动复制完整 SHA。');
    }
  }
  return (
    <>
      <div className="repository-commits-heading">
        <strong>最近提交</strong>
        <button className="text-button" type="button" onClick={() => void commits.reload()}>
          <RefreshCw size={13} />
          刷新提交
        </button>
      </div>
      <ErrorBanner error={commits.error} retry={commits.reload} />
      {commits.loading ? (
        <Loading />
      ) : !commits.error && !commits.data?.commits.length ? (
        <p className="field-note">这个分支暂无可查看的提交。</p>
      ) : (
        <ul className="repository-commit-list">
          {commits.data?.commits.map((commit) => (
            <li key={commit.sha}>
              <GitCommitHorizontal size={17} />
              <div className="repository-commit-detail">
                <strong title={commit.subject}>{commit.subject || '无提交说明'}</strong>
                <code>{commit.sha}</code>
                <small>
                  {[commit.authorName, commitDate(commit.authoredAt)].filter(Boolean).join(' · ')}
                </small>
              </div>
              {onSelect ? (
                <button
                  className="button secondary small"
                  type="button"
                  aria-label={`选择提交 ${commit.sha.slice(0, 12)}`}
                  aria-pressed={selectedSha === commit.sha}
                  onClick={() => onSelect(commit, branch)}
                >
                  {selectedSha === commit.sha ? (
                    <>
                      <Check size={14} />
                      已选
                    </>
                  ) : (
                    '选择'
                  )}
                </button>
              ) : (
                <button
                  className="button secondary icon-button"
                  type="button"
                  title="复制完整 SHA"
                  aria-label={`复制提交 ${commit.sha.slice(0, 12)} 的完整 SHA`}
                  onClick={() => void copy(commit.sha)}
                >
                  <Copy size={14} />
                </button>
              )}
            </li>
          ))}
        </ul>
      )}
      {notice && (
        <p className="field-note" role="status">
          {notice}
        </p>
      )}
    </>
  );
}

export function RepositoryDetails({
  user,
  projectId,
  repository,
  onClose,
  onSynced,
  origin,
  originQuery,
  panel,
  actions,
  graphBack,
}: {
  projectId: string;
  repository: Repository;
  user: User;
  onClose: () => void;
  onSynced?: () => void;
  origin?: string;
  originQuery?: string;
  panel?: string;
  actions?: ReactNode;
  graphBack?: GraphResourceReturn;
}) {
  const [checking, setChecking] = useState(false);
  const [connection, setConnection] = useState<{ ok: true; defaultBranch: string | null }>();
  const [error, setError] = useState('');
  const canInspect = user.role !== 'VIEWER';
  const pane = (next: string) =>
    '#' +
    projectResourcePath(projectId, {
      ...graphBack,
      resource: 'repositories',
      repositoryId: repository.id,
      origin,
      originQuery,
      panel: next === panel ? undefined : next,
    });
  async function checkConnection() {
    setChecking(true);
    setError('');
    setConnection(undefined);
    try {
      const result = await api<{ ok: true; defaultBranch: string | null }>(
        `${repositoryPath(projectId, repository.id)}/connection`,
      );
      setConnection(result);
    } catch (err) {
      setError(message(err));
    } finally {
      setChecking(false);
    }
  }
  return (
    <InlineEditor title={repository.name} onClose={onClose} wide>
      <div className="form-body">
        <p className="repository-url mono">{repository.cloneUrl}</p>
        <details className="advanced-options">
          <summary>仓库 ID</summary>
          <code>{repository.id}</code>
        </details>
        <div className="repository-detail-actions">
          {actions}
          {canInspect && (
            <>
              <button
                className="button secondary"
                type="button"
                onClick={() => void checkConnection()}
                disabled={checking}
              >
                <Wifi size={16} />
                {checking ? '正在测试…' : '测试连接'}
              </button>
              <a
                className="button primary"
                href={pane('commits')}
                aria-current={panel === 'commits' ? 'page' : undefined}
              >
                <GitBranch size={16} />
                浏览分支与提交
              </a>
            </>
          )}
          <a
            className="text-link"
            href={'#' + projectGraphPath(projectId, { origin, originQuery })}
          >
            打开项目执行图 →
          </a>
        </div>
        <ErrorBanner error={error} />
        {connection && (
          <p className="success-notice" role="status">
            <CircleCheck size={16} />
            连接成功
            {connection.defaultBranch ? `，远程默认分支为 ${connection.defaultBranch}。` : '。'}
          </p>
        )}
        {canInspect && panel === 'commits' && (
          <RepositoryBrowser projectId={projectId} repository={repository} onSynced={onSynced} />
        )}
      </div>
    </InlineEditor>
  );
}
