import { useEffect, useState } from 'react';
import { formatTime, message, navigate, post } from '../../api';
import { ErrorBanner, Modal } from '../../components';
import {
  configFilesPath,
  fileStates,
  validations,
  type FilePreview,
  type FileTarget,
} from './config-file-types';
import './config-files.css';

function Digest({ value }: { value: string | null }) {
  return value ? <code className="file-config-digest">{value}</code> : <>—</>;
}

function FileDiff({ target }: { target: FileTarget }) {
  const diff = target.diff;
  if (!diff) return null;
  return (
    <details className="file-config-diff">
      <summary>查看差异</summary>
      <div className="file-config-diff-lines" aria-label={target.name + ' 的文件差异'} tabIndex={0}>
        {diff.lines.map((line, i) => (
          <div key={i} className={'file-config-' + line.kind}>
            <span title="目标文件行号">{line.oldLine}</span>
            <span title="参考文件行号">{line.newLine}</span>
            <code>
              {line.kind === 'add' ? '+' : line.kind === 'remove' ? '−' : ' '} {line.text}
            </code>
          </div>
        ))}
      </div>
      {diff.truncated && <small>差异较大，当前仅展示部分行。完整版本以 SHA-256 摘要为准。</small>}
    </details>
  );
}

export function ConfigFilePreview({ report, onBack }: { report: FilePreview; onBack: () => void }) {
  const [selected, setSelected] = useState<string[]>([]);
  const [frozen, setFrozen] = useState<FileTarget[]>();
  const [creates, setCreates] = useState<string[]>([]);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  const [expired, setExpired] = useState(() => Date.now() >= report.expiresAt);
  useEffect(() => {
    const timer = window.setTimeout(
      () => setExpired(true),
      Math.max(0, report.expiresAt - Date.now()),
    );
    return () => window.clearTimeout(timer);
  }, [report.expiresAt]);
  const eligible = report.targets.filter((t) => t.state === 'DIFFERENT' || t.state === 'MISSING');
  async function distribute() {
    if (
      !frozen ||
      busy ||
      expired ||
      frozen.some((t) => t.state === 'MISSING' && !creates.includes(t.serverId))
    )
      return;
    setBusy(true);
    setError('');
    try {
      const { taskId } = await post<{ taskId: string }>(
        configFilesPath + '/previews/' + report.id + '/confirm',
        {
          serverIds: frozen.map((t) => t.serverId),
          createServerIds: creates,
        },
      );
      navigate('/tasks/' + taskId);
    } catch (cause) {
      setError(message(cause));
    } finally {
      setBusy(false);
    }
  }
  return (
    <section className="inspection-section" aria-label="文件差异预览">
      <div className="inspection-heading">
        <h3>文件差异预览</h3>
        <button type="button" className="button secondary small" onClick={onBack}>
          返回调整
        </button>
      </div>
      <p>
        <code className="file-config-path">{report.path}</code>
      </p>
      <div className="file-config-meta">
        <span>
          参考 SHA-256 <Digest value={report.sourceDigest} />
        </span>
        <span>替换前校验 · {validations[report.validation]}</span>
        {report.sensitive && <span>敏感文件 · 仅显示摘要</span>}
        <span>预览有效至 {formatTime(report.expiresAt)}</span>
      </div>
      <div className="table-scroll">
        <table>
          <thead>
            <tr>
              <th>分发目标</th>
              <th>比较结果</th>
              <th>当前 SHA-256</th>
            </tr>
          </thead>
          <tbody>
            {report.targets.map((t) => (
              <tr key={t.serverId}>
                <th scope="row">
                  <label className="checkbox-row">
                    <input
                      type="checkbox"
                      disabled={expired || !['DIFFERENT', 'MISSING'].includes(t.state)}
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
                </th>
                <td>
                  {fileStates[t.state]}
                  {!report.sensitive && <FileDiff target={t} />}
                </td>
                <td>
                  <Digest value={t.digest} />
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      </div>
      {report.taskId ? (
        <a className="text-link" href={'#/tasks/' + report.taskId}>
          查看已提交的分发任务
        </a>
      ) : expired ? (
        <p className="field-note" role="status">
          预览已过期，请返回并重新读取目标文件。
        </p>
      ) : eligible.length ? (
        <div className="row-actions">
          <button
            type="button"
            className="button primary"
            disabled={!selected.length}
            onClick={() => {
              setFrozen(eligible.filter((t) => selected.includes(t.serverId)));
              setCreates([]);
              setError('');
            }}
          >
            核对分发名单（{selected.length} 台）
          </button>
        </div>
      ) : (
        <p className="field-note">本次没有可分发的差异或缺失文件。</p>
      )}
      {frozen && (
        <Modal title="确认配置文件分发" onClose={() => setFrozen(undefined)} busy={busy} wide>
          <div className="form-body inspection-section">
            <p>
              将参考文件写入以下 {frozen.length} 台服务器的{' '}
              <code className="file-config-path">{report.path}</code>
              。各机写入前复核旧版本，校验通过后分别替换。
            </p>
            <p>
              新 SHA-256 <Digest value={report.sourceDigest} />
            </p>
            <p>替换前校验 · {validations[report.validation]}</p>
            <div className="table-scroll">
              <table>
                <thead>
                  <tr>
                    <th>服务器</th>
                    <th>旧 SHA-256</th>
                    <th>写入操作</th>
                  </tr>
                </thead>
                <tbody>
                  {frozen.map((t) => (
                    <tr key={t.serverId}>
                      <th scope="row">{t.name}</th>
                      <td>
                        <Digest value={t.digest} />
                      </td>
                      <td>
                        {t.state === 'MISSING' ? (
                          <label className="checkbox-row">
                            <input
                              type="checkbox"
                              disabled={busy}
                              checked={creates.includes(t.serverId)}
                              onChange={(e) =>
                                setCreates(
                                  e.target.checked
                                    ? [...creates, t.serverId]
                                    : creates.filter((id) => id !== t.serverId),
                                )
                              }
                            />
                            允许在 {t.name} 创建此文件
                          </label>
                        ) : (
                          '替换现有文件'
                        )}
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
            {expired && <p role="status">预览已过期，请重新预览。</p>}
            <ErrorBanner error={error} />
          </div>
          <div className="modal-footer">
            <button
              type="button"
              className="button secondary"
              disabled={busy}
              onClick={() => setFrozen(undefined)}
            >
              返回预览
            </button>
            <button
              type="button"
              className="button primary"
              disabled={
                busy ||
                expired ||
                frozen.some((t) => t.state === 'MISSING' && !creates.includes(t.serverId))
              }
              onClick={() => void distribute()}
            >
              {busy ? '正在提交…' : '确认分发'}
            </button>
          </div>
        </Modal>
      )}
    </section>
  );
}
