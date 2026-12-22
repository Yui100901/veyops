import { useState } from 'react';
import type { FormEvent } from 'react';
import { api, ApiError, message, post } from '../../api';
import { ErrorBanner, Field, Modal } from '../../components';
import { fieldNames, inspectionsPath } from './configuration-inspections';
import type { ConfigurationBaseline, InspectionReport } from './configuration-inspections';

function CadenceField({
  value,
  setValue,
  disabled,
}: {
  value: string;
  setValue: (interval: string) => void;
  disabled: boolean;
}) {
  return (
    <Field label="定时盘点间隔（分钟）" hint="留空表示仅手动盘点。定时间隔为 1 至 10,080 分钟。">
      <input
        type="number"
        value={value}
        min="1"
        max="10080"
        step="1"
        aria-label="定时盘点间隔（分钟）"
        placeholder="仅手动盘点"
        disabled={disabled}
        onChange={(event) => setValue(event.target.value)}
      />
    </Field>
  );
}

type ScheduleReview = { targetHash: string; targets: { id: string; name: string; host: string }[] };
export function InspectionSchedule({
  baseline,
  onClose,
  onSaved,
  onConflict,
}: {
  baseline: ConfigurationBaseline;
  onClose: () => void;
  onSaved: () => void;
  onConflict: () => void;
}) {
  const [interval, setInterval] = useState(
    String(baseline.intervalMinutes ?? baseline.pausedIntervalMinutes ?? ''),
  );
  const [busy, setBusy] = useState(false);
  const [conflict, setConflict] = useState(false);
  const [error, setError] = useState('');
  const minutes = interval ? Number(interval) : null;
  const [review, setReview] = useState<ScheduleReview | null>(null);
  const resume = Boolean(baseline.pausedReason && minutes);
  const path = inspectionsPath + '/baselines/' + encodeURIComponent(baseline.groupId) + '/schedule';

  async function save(event: FormEvent) {
    event.preventDefault();
    if (busy || conflict || minutes === baseline.intervalMinutes) return;
    setBusy(true);
    setError('');
    try {
      const input = {
        expectedVersion: baseline.version,
        expectedIntervalMinutes: baseline.intervalMinutes,
        intervalMinutes: minutes,
      };
      if (resume && !review) {
        setReview(await post<ScheduleReview>(path + '/preview', input));
        return;
      }
      await api(path, {
        method: 'PATCH',
        body: JSON.stringify({ ...input, expectedTargetHash: review?.targetHash }),
      });
      onSaved();
    } catch (cause) {
      if (cause instanceof ApiError && cause.status === 409) {
        setConflict(true);
        onConflict();
      }
      setError(message(cause));
    } finally {
      setBusy(false);
    }
  }

  return (
    <Modal title={'盘点计划 · ' + baseline.groupName} busy={busy} onClose={onClose}>
      <form onSubmit={save}>
        <div className="form-body">
          {baseline.pausedReason && (
            <p className="monitor-note" role="status">
              {baseline.pausedReason}
            </p>
          )}
          <CadenceField
            value={interval}
            setValue={(value) => {
              setInterval(value);
              setReview(null);
            }}
            disabled={busy}
          />
          {review && (
            <section aria-label="恢复盘点确认">
              <strong>
                确认每 {minutes} 分钟盘点以下 {review.targets.length} 台服务器
              </strong>
              <ul>
                {review.targets.map((item) => (
                  <li key={item.id}>
                    {item.name} · {item.host}
                  </li>
                ))}
              </ul>
            </section>
          )}
          {baseline.intervalMinutes !== null && interval && (
            <button
              className="button secondary small"
              type="button"
              disabled={busy}
              onClick={() => setInterval('')}
            >
              改为仅手动盘点
            </button>
          )}
          <ErrorBanner error={error} />
        </div>
        <div className="modal-footer">
          <button className="button secondary" type="button" onClick={onClose} disabled={busy}>
            取消
          </button>
          <button
            className="button primary"
            disabled={busy || conflict || minutes === baseline.intervalMinutes}
          >
            {resume ? (review ? '确认恢复盘点' : '预览盘点名单') : '保存盘点计划'}
          </button>
        </div>
      </form>
    </Modal>
  );
}

export function BaselineApproval({
  report,
  baseline,
  onClose,
  onSaved,
  onConflict,
}: {
  report: InspectionReport;
  baseline?: ConfigurationBaseline;
  onClose: () => void;
  onSaved: (baseline: ConfigurationBaseline) => void;
  onConflict: () => void;
}) {
  // Hold the version and sample the operator reviewed until this dialog closes.
  const [version] = useState(baseline?.version ?? 0);
  const available = report.hosts.filter((host) =>
    host.fields.some((field) => field.actual !== null),
  );
  const [reference, setReference] = useState(() => {
    const preferred = baseline?.referenceServerId ?? report.referenceServerId;
    return (
      available.find((host) => host.serverId === preferred)?.serverId ??
      available[0]?.serverId ??
      ''
    );
  });
  const host = available.find((item) => item.serverId === reference);
  const [fields, setFields] = useState(() =>
    (baseline?.fields ?? report.fields).filter((key) =>
      host?.fields.some((field) => field.key === key && field.actual !== null),
    ),
  );
  const selected =
    host?.fields.filter((field) => fields.includes(field.key) && field.actual !== null) ?? [];
  const [interval, setInterval] = useState('');
  const [busy, setBusy] = useState(false);
  const [conflict, setConflict] = useState(false);
  const [error, setError] = useState('');
  const newInterval = interval ? Number(interval) : null;
  const validInterval =
    newInterval === null ||
    (Number.isInteger(newInterval) && newInterval >= 1 && newInterval <= 10080);

  async function approve(event: FormEvent) {
    event.preventDefault();
    if (busy || conflict || !selected.length || !validInterval || !report.groupId) return;
    setBusy(true);
    setError('');
    try {
      const saved = await post<ConfigurationBaseline>(
        inspectionsPath + '/baselines/' + encodeURIComponent(report.groupId),
        {
          reportId: report.id,
          referenceServerId: reference,
          fields: selected.map((field) => field.key),
          expectedVersion: version,
          confirmed: true,
          ...(version === 0 ? { intervalMinutes: newInterval } : {}),
        },
      );
      onSaved(saved);
    } catch (cause) {
      if (cause instanceof ApiError && cause.status === 409) {
        setConflict(true);
        onConflict();
      }
      setError(message(cause));
    } finally {
      setBusy(false);
    }
  }

  return (
    <Modal title={version ? '更新分组基线' : '建立分组基线'} onClose={onClose} busy={busy} wide>
      <form onSubmit={approve}>
        <div className="form-body">
          <p className="monitor-note">
            确认后，「{report.groupName}」将使用以下实测值作为基线 v{version + 1}
            。历史盘点保留原版本。
          </p>
          <Field label="取值服务器">
            <select
              aria-label="取值服务器"
              value={reference}
              disabled={busy}
              onChange={(event) => setReference(event.target.value)}
            >
              {available.map((item) => (
                <option key={item.serverId} value={item.serverId}>
                  {item.name}
                </option>
              ))}
            </select>
          </Field>
          <fieldset className="inspection-fields">
            <legend>跟踪字段与基准值</legend>
            {host?.fields.map((field) => (
              <label key={field.key} className="checkbox-row inspection-field">
                <input
                  type="checkbox"
                  checked={field.actual !== null && fields.includes(field.key)}
                  disabled={busy || field.actual === null}
                  onChange={(event) =>
                    setFields(
                      event.target.checked
                        ? [...fields, field.key]
                        : fields.filter((key) => key !== field.key),
                    )
                  }
                />
                <span>
                  {fieldNames[field.key] ?? field.key}
                  <small>{field.actual ?? '未采集到'}</small>
                </span>
              </label>
            ))}
          </fieldset>
          {version === 0 && (
            <CadenceField value={interval} setValue={setInterval} disabled={busy} />
          )}
          <ErrorBanner error={error} />
        </div>
        <div className="modal-footer">
          <button type="button" className="button secondary" onClick={onClose} disabled={busy}>
            取消
          </button>
          <button
            className="button primary"
            disabled={busy || conflict || !selected.length || !validInterval}
          >
            {busy ? '保存中…' : `确认保存基线 v${version + 1}`}
          </button>
        </div>
      </form>
    </Modal>
  );
}
