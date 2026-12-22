import { useState } from 'react';
import { api, message, post, useResource } from '../../api';
import { ErrorBanner, Field, Loading, Modal } from '../../components';

type Rule = {
  mode: 'INHERIT' | 'DISABLED' | 'DAYS' | 'LAST';
  value?: number;
  includeFailures?: boolean;
};
type Pair = { history: Rule; logs: Rule };
type Settings = { automatic: boolean; defaults: Pair; projects: Record<string, Pair> };
type Saved = { settings: Settings; revision: string };
type Config = Saved & { projects: { id: string; name: string }[]; standalone: boolean };
type Preview = {
  previewHash: string;
  groups: number;
  history: number;
  logs: number;
  estimatedBytes: number;
  skipped: Record<string, number>;
  batchSize: number;
};
const endpoint = '/run-retention';

function RuleFields({
  title,
  rule,
  override,
  change,
}: {
  title: string;
  rule: Rule;
  override: boolean;
  change: (next: Rule) => void;
}) {
  const days = rule.mode === 'DAYS';
  return (
    <fieldset className="graph-field-card">
      <legend>{title}</legend>
      <div className="form-grid">
        <Field label={title + '保留方式'}>
          <select
            value={rule.mode}
            onChange={(e) => {
              const mode = e.target.value as Rule['mode'];
              change(mode === 'DAYS' || mode === 'LAST' ? { mode, value: 30 } : { mode });
            }}
          >
            {override && <option value="INHERIT">继承系统设置</option>}
            <option value="DISABLED">禁用清理</option>
            <option value="DAYS">按结束天数</option>
            <option value="LAST">保留最近批次</option>
          </select>
        </Field>
        {(days || rule.mode === 'LAST') && (
          <Field label={title + (days ? '保留天数' : '保留批次数')}>
            <input
              type="number"
              required
              min={1}
              max={days ? 3650 : 10000}
              value={rule.value || ''}
              onChange={(e) => change({ ...rule, value: Number(e.target.value) })}
            />
          </Field>
        )}
      </div>
      {(days || rule.mode === 'LAST') && (
        <label className="checkbox-row">
          <input
            type="checkbox"
            checked={!!rule.includeFailures}
            onChange={(e) => change({ ...rule, includeFailures: e.target.checked })}
          />
          同时清理已到期的失败、取消和超时记录
        </label>
      )}
    </fieldset>
  );
}

export function RunRetention({ onClose }: { onClose: () => void }) {
  const current = useResource<Config>(endpoint);
  const [draft, setDraft] = useState<Settings>();
  const [scope, setScope] = useState('');
  const [saved, setSaved] = useState<Saved>();
  const [preview, setPreview] = useState<Preview>();
  const [confirmed, setConfirmed] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  const [notice, setNotice] = useState('');
  const data = saved ?? current.data;
  const value = draft ?? data?.settings;
  const pair: Pair | undefined = scope
    ? (value?.projects[scope] ?? { history: { mode: 'INHERIT' }, logs: { mode: 'INHERIT' } })
    : value?.defaults;
  function change(settings: Settings) {
    setDraft(settings);
    setPreview(undefined);
    setConfirmed(false);
    setNotice('');
    setError('');
  }
  function edit(key: keyof Pair, rule: Rule) {
    if (!pair || !value) return;
    const next = { ...pair, [key]: rule };
    if (!scope) return change({ ...value, defaults: next });
    const projects = { ...value.projects, [scope]: next };
    if (next.logs.mode === 'INHERIT' && next.history.mode === 'INHERIT') delete projects[scope];
    change({ ...value, projects });
  }
  async function request(action: 'preview' | 'save' | 'execute') {
    if (!data || !value || busy) return;
    const revision = data.revision;
    setBusy(true);
    setNotice('');
    setError('');
    setConfirmed(false);
    try {
      if (action === 'preview') {
        setPreview(await post<Preview>(endpoint + '/preview', { settings: value, revision }));
      } else if (action === 'save' && preview) {
        const response = await api<Saved>(endpoint, {
          method: 'PUT',
          body: JSON.stringify({ settings: value, revision, previewHash: preview.previewHash }),
        });
        setSaved(response);
        setDraft(undefined);
        setPreview(undefined);
        setNotice(
          response.settings.automatic
            ? '策略已保存，独立 Worker 将按小时清理。'
            : '策略已保存，自动清理已关闭。',
        );
      } else if (action === 'execute' && preview && !draft && confirmed) {
        const result = await post<{
          history: number;
          logs: number;
          deferred: number;
          remaining: number;
        }>(endpoint + '/execute', { revision, previewHash: preview.previewHash });
        setPreview(undefined);
        setNotice(
          '已归档 ' +
            result.history +
            ' 条运行，清理 ' +
            result.logs +
            ' 份日志，延期 ' +
            result.deferred +
            ' 份。' +
            (result.remaining ? '可再次预览剩余批次。' : ''),
        );
      }
    } catch (e) {
      setPreview(undefined);
      setError(message(e));
    } finally {
      setBusy(false);
    }
  }
  return (
    <Modal title="运行历史与任务日志" busy={busy} onClose={onClose}>
      <div className="form-body">
        <ErrorBanner
          error={current.error || error}
          retry={current.error ? current.reload : undefined}
        />
        {current.loading && <Loading />}
        {current.data && !current.data.standalone && <p>仅独立 Go 控制面可管理自动保留策略。</p>}
        {current.data?.standalone && pair && value && (
          <fieldset disabled={busy}>
            <p className="field-note">
              运行历史按项目和入口统计，多机及其重试算一批。独立任务按项目和任务类型统计日志。保留策略不会清除部署目录和产物。
            </p>
            <Field label="编辑范围">
              <select value={scope} onChange={(e) => setScope(e.target.value)}>
                <option value="">系统默认</option>
                {current.data.projects.map((p) => (
                  <option key={p.id} value={p.id}>
                    {p.name}
                    {value.projects[p.id] ? ' · 已单独设置' : ''}
                  </option>
                ))}
              </select>
            </Field>
            <RuleFields
              title="运行历史"
              rule={pair.history}
              override={!!scope}
              change={(r) => edit('history', r)}
            />
            <RuleFields
              title="任务日志"
              rule={pair.logs}
              override={!!scope}
              change={(r) => edit('logs', r)}
            />
            <label className="checkbox-row">
              <input
                type="checkbox"
                checked={value.automatic}
                onChange={(e) => change({ ...value, automatic: e.target.checked })}
              />
              启用全系统定时清理（每小时）
            </label>
            <p className="field-note">
              预览和执行均覆盖所有项目，包含项目单独设置。保存启用后将自动处理符合条件的存量记录。
            </p>
            {preview && (
              <>
                <strong>全系统清理预览</strong>
                <p>
                  运行 {preview.history} 条（{preview.groups} 批） · 日志 {preview.logs} 份 ·
                  预计释放日志空间 {(preview.estimatedBytes / 1048576).toFixed(2)} MiB
                </p>
                {Object.entries(preview.skipped).map(([why, n]) => (
                  <div className="setting-row" key={why}>
                    <span>{why}</span>
                    <strong>{n} 批</strong>
                  </div>
                ))}
                {!draft && !!(preview.history + preview.logs) && (
                  <label className="checkbox-row">
                    <input
                      type="checkbox"
                      checked={confirmed}
                      onChange={(e) => setConfirmed(e.target.checked)}
                    />
                    确认按已保存策略执行，最多 {preview.batchSize} 批。已删除的日志无法恢复。
                  </label>
                )}
              </>
            )}
            {notice && <p role="status">{notice}</p>}
          </fieldset>
        )}
      </div>
      <div className="modal-footer">
        <button className="button secondary" disabled={busy} onClick={onClose}>
          关闭
        </button>
        {current.data?.standalone && (
          <>
            <button
              className="button secondary"
              disabled={busy}
              onClick={() => void request('preview')}
            >
              预览全部项目
            </button>
            {draft ? (
              <button
                className="button primary"
                disabled={!preview || busy}
                onClick={() => void request('save')}
              >
                保存策略
              </button>
            ) : (
              <button
                className="button danger"
                disabled={!confirmed || !preview || busy}
                onClick={() => void request('execute')}
              >
                执行本次清理
              </button>
            )}
          </>
        )}
      </div>
    </Modal>
  );
}
