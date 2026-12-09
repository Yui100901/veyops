import { useState } from 'react';
import { message, navigate, post, useResource } from '../../api';
import { Confirm, ErrorBanner, Loading, RefreshButton, Section } from '../../components';
import { ConfigFilePreview } from './ConfigFilePreview';
import { configFilesPath, validations, type FilePreview, type FileTask } from './config-file-types';
import { comparisonPath } from './configuration-inspections';

const outcomes: Record<string, string> = {
  APPLIED: '已写入',
  RESTORED: '已恢复',
  CONFLICT: '版本或路径冲突',
  VALIDATION_FAILED: '校验失败',
  FAILED: '执行失败',
  UNKNOWN: '执行结果未知',
  PENDING: '待处理',
  QUEUED: '已排队',
  RUNNING: '执行中',
  TIMED_OUT: '已超时',
  SKIPPED: '已跳过',
  SUCCESS: '成功',
  CANCELLED: '已取消',
  CANCEL_REQUESTED: '取消中',
  NEEDS_ATTENTION: '需核实',
  DENIED: '权限不足',
  OFFLINE: '主机不可达',
  UNAVAILABLE: '主机不可达',
};
export function ConfigFileTask({
  taskId,
  done,
  canOperate,
}: {
  taskId: string;
  done: boolean;
  canOperate: boolean;
}) {
  const path = configFilesPath + '/tasks/' + taskId;
  const detail = useResource<FileTask>(path, done ? 0 : 2000);
  const [report, setReport] = useState<FilePreview>();
  const [selected, setSelected] = useState<string[]>([]);
  const [restore, setRestore] = useState<FileTask['targets'][number]>();
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  const task = detail.data;
  const retryIds =
    task?.targets
      .filter((t) => t.canRetry && selected.includes(t.serverId))
      .map((t) => t.serverId) ?? [];
  async function retry() {
    if (busy || !retryIds.length) return;
    setBusy(true);
    setError('');
    try {
      setReport(await post<FilePreview>(path + '/retry-preview', { serverIds: retryIds }));
    } catch (cause) {
      setError(message(cause));
    } finally {
      setBusy(false);
    }
  }
  async function recover() {
    if (busy || !restore) return;
    setBusy(true);
    setError('');
    try {
      const response = await post<{ taskId: string }>(path + '/restore', {
        serverId: restore.serverId,
      });
      setRestore(undefined);
      navigate('/tasks/' + response.taskId);
    } catch (cause) {
      setError(message(cause));
    } finally {
      setBusy(false);
    }
  }
  return (
    <Section
      title={task?.mode === 'RESTORE' ? '配置文件恢复结果' : '配置文件分发结果'}
      action={<RefreshButton onClick={detail.reload} />}
    >
      <ErrorBanner error={detail.error} retry={detail.reload} />
      {detail.loading && <Loading />}
      {task &&
        (report ? (
          <ConfigFilePreview key={report.id} report={report} onBack={() => setReport(undefined)} />
        ) : (
          <div className="inspection-section">
            <div className="file-config-meta">
              <span>
                目标路径 · <code className="file-config-path">{task.path}</code>
              </span>
              <span>
                分发版本 SHA-256 · <code className="file-config-digest">{task.sourceDigest}</code>
              </span>
              <span>
                校验 · {validations[task.validation]}
                {task.sensitive ? ' · 敏感文件' : ''}
              </span>
            </div>
            <div className="table-scroll">
              <table>
                <thead>
                  <tr>
                    <th>服务器</th>
                    <th>结果</th>
                    <th>后续操作</th>
                  </tr>
                </thead>
                <tbody>
                  {task.targets.map((t) => (
                    <tr key={t.serverId}>
                      <th scope="row">
                        {canOperate && t.canRetry && done ? (
                          <label className="checkbox-row">
                            <input
                              type="checkbox"
                              disabled={busy}
                              checked={selected.includes(t.serverId)}
                              onChange={(e) =>
                                setSelected(
                                  e.target.checked
                                    ? [...selected, t.serverId]
                                    : selected.filter((id) => id !== t.serverId),
                                )
                              }
                            />
                            {t.name}
                          </label>
                        ) : (
                          t.name
                        )}
                      </th>
                      <td>{outcomes[t.status] ?? t.status}</td>
                      <td>
                        <div className="row-actions">
                          {t.restoreTaskId && (
                            <a className="text-link" href={'#/tasks/' + t.restoreTaskId}>
                              查看恢复任务
                            </a>
                          )}
                          {t.restored && <span>已恢复上一版</span>}
                          {canOperate && t.canRestore && done && (
                            <button
                              type="button"
                              className="text-button"
                              disabled={busy}
                              onClick={() => {
                                setRestore(t);
                                setError('');
                              }}
                            >
                              恢复 {t.name} 的上一版
                            </button>
                          )}
                          {!t.restored &&
                            !t.restoreTaskId &&
                            !(canOperate && t.canRestore && done) &&
                            '—'}
                        </div>
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
            <ErrorBanner error={restore ? '' : error} />
            <div className="row-actions">
              {canOperate && done && task.targets.some((t) => t.canRetry) && (
                <button
                  type="button"
                  className="button secondary small"
                  disabled={!retryIds.length || busy}
                  onClick={() => void retry()}
                >
                  {busy && !restore ? '读取中…' : '重新预览所选失败机'}（{retryIds.length} 台）
                </button>
              )}
              {canOperate &&
                done &&
                task.targets.some((t) => t.status === 'APPLIED' || t.status === 'RESTORED') && (
                  <a className="text-link" href="#/operations/tasks">
                    前往运维命令重载服务
                  </a>
                )}
              {canOperate && (
                <a className="text-link" href={'#' + comparisonPath('files')}>
                  发起文件对比
                </a>
              )}
            </div>
          </div>
        ))}
      {restore && task && (
        <Confirm
          title={'恢复 ' + restore.name + ' 的上一版？'}
          description={
            '恢复 ' +
            task.path +
            ' 到该主机本次分发前的状态。若分发前文件不存在，恢复会移除本次创建的文件。' +
            (restore.status === 'UNKNOWN' || restore.status === 'NEEDS_ATTENTION'
              ? '系统将核对该主机的分发记录，仅在确认本次写入后恢复。'
              : '')
          }
          busy={busy}
          error={error}
          onConfirm={() => void recover()}
          onClose={() => {
            setRestore(undefined);
            setError('');
          }}
          label="确认单机恢复"
        />
      )}
    </Section>
  );
}
