import { formatTime } from '../../../api';
import { Status } from '../../../components';
import { bytes } from '../../infrastructure/monitoring-data';
import {
  copyStates,
  jobErrors,
  jobNames,
  type BackupCopy,
  type ProtectionJob,
} from './protection-model';

export function TaskLink({ id, label = '查看任务' }: { id: string; label?: string }) {
  return (
    <a className="text-link" href={'#/tasks/' + encodeURIComponent(id)}>
      {label}
    </a>
  );
}

export function CopyTable({
  rows,
  name,
  change,
  verify,
  disabled,
}: {
  rows: BackupCopy[];
  name: (id: string) => string;
  change?: (copy: BackupCopy) => void;
  verify?: (copy: BackupCopy) => void;
  disabled: boolean;
}) {
  if (!rows.length) return <p className="mini-empty">还没有异机备份副本。</p>;
  return (
    <div className="table-scroll">
      <table className="protection-table">
        <thead>
          <tr>
            <th>副本与来源</th>
            <th>存放位置</th>
            <th>大小 / 状态</th>
            <th>最近恢复验证</th>
            {change && <th>操作</th>}
          </tr>
        </thead>
        <tbody>
          {rows.map((c) => (
            <tr key={c.id}>
              <td>
                <details>
                  <summary>{formatTime(c.createdAt)}</summary>
                  <dl className="protection-evidence">
                    <dt>副本 ID</dt>
                    <dd>
                      <code>{c.id}</code>
                    </dd>
                    <dt>SHA-256</dt>
                    <dd>
                      <code>{c.sha256}</code>
                    </dd>
                    <dt>备份任务</dt>
                    <dd>
                      <TaskLink id={c.taskId} />
                    </dd>
                  </dl>
                </details>
                <small>
                  {name(c.sourceServerId)} · {c.sourceDatabase}
                </small>
              </td>
              <td>
                {name(c.storageServerId)}
                <small className="protection-path">{c.path}</small>
              </td>
              <td>
                {bytes(c.size)}
                <small>
                  {copyStates[c.status]}
                  {c.pinned && ' · 已固定'}
                </small>
              </td>
              <td>{c.lastVerifiedAt ? formatTime(c.lastVerifiedAt) : '尚未验证恢复'}</td>
              {change && (
                <td>
                  {c.status === 'AVAILABLE' && (
                    <div className="row-actions">
                      {verify && (
                        <button
                          className="button secondary small"
                          type="button"
                          disabled={disabled}
                          onClick={() => verify(c)}
                        >
                          恢复演练
                        </button>
                      )}
                      <button
                        className="text-button"
                        type="button"
                        disabled={disabled}
                        onClick={() => change(c)}
                      >
                        {c.pinned ? '取消固定' : '固定'}
                      </button>
                    </div>
                  )}
                </td>
              )}
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  );
}

export function JobTable({ rows, name }: { rows: ProtectionJob[]; name: (id: string) => string }) {
  if (!rows.length) return <p className="mini-empty">还没有备份、演练或清理任务。</p>;
  return (
    <div className="table-scroll">
      <table className="protection-table">
        <thead>
          <tr>
            <th>任务</th>
            <th>提交 / 完成时间</th>
            <th>结果</th>
            <th>关联副本与验证目标</th>
          </tr>
        </thead>
        <tbody>
          {rows.map((j) => (
            <tr key={j.taskId}>
              <td>
                <TaskLink id={j.taskId} label={jobNames[j.kind]} />
              </td>
              <td>
                {formatTime(j.createdAt)}
                {j.finishedAt && <small>{formatTime(j.finishedAt)}</small>}
              </td>
              <td>
                <Status value={j.status} />
                {j.errorCode && <small>{jobErrors[j.errorCode] ?? j.errorCode}</small>}
              </td>
              <td>
                {j.copyId && <code>{j.copyId}</code>}
                {j.validationServerId && (
                  <small>
                    {name(j.validationServerId)}
                    {j.validationDatabase && ' · ' + j.validationDatabase}
                  </small>
                )}
                {!j.copyId && !j.validationServerId && '—'}
              </td>
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  );
}
