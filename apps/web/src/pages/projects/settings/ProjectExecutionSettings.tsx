import { useState, type FormEvent } from 'react';
import { api, message, useResource } from '../../../api';
import { ErrorBanner, Field, Loading, Section } from '../../../components';
import type {
  ProjectExecutionOverrides,
  ProjectExecutionSettings,
  SystemRuntimeDefaults,
  User,
} from '../../../models';

const labels = {
  defaultMaxParallelTargets: '单批运维并行目标数',
  targetWorkspaceRoot: '目标端工作根目录',
  logRetentionDays: '任务日志保留天数',
};
const keys = Object.keys(labels) as (keyof typeof labels)[];
function settingValue(key: keyof SystemRuntimeDefaults, value: string | number) {
  if (key === 'logRetentionDays') return value === 0 ? '一直保留' : value + ' 天';
  if (key === 'defaultMaxParallelTargets') return value + ' 台';
  return String(value);
}

export function ExecutionSettingsFields({
  values,
  system,
}: {
  values: ProjectExecutionOverrides;
  system?: SystemRuntimeDefaults;
}) {
  const placeholder = (key: keyof SystemRuntimeDefaults) =>
    system ? '继承系统 · ' + settingValue(key, system[key]) : undefined;
  return (
    <div className="form-grid form-grid--settings">
      <Field
        label={labels.defaultMaxParallelTargets}
        hint="一项批量运维任务可同时操作的服务器数量，范围 1–10 台。"
      >
        <input
          type="number"
          name="defaultMaxParallelTargets"
          min={1}
          max={10}
          required={!system}
          defaultValue={values.defaultMaxParallelTargets ?? ''}
          placeholder={placeholder('defaultMaxParallelTargets')}
        />
      </Field>
      <Field
        label={labels.targetWorkspaceRoot}
        hint="目标端按「项目标识/执行 ID」创建执行目录。可填写绝对路径或 ~/ 开头的目录。"
      >
        <input
          name="targetWorkspaceRoot"
          maxLength={512}
          required={!system}
          defaultValue={values.targetWorkspaceRoot ?? ''}
          placeholder={placeholder('targetWorkspaceRoot')}
        />
      </Field>
      <Field
        label={labels.logRetentionDays}
        hint="已结束任务的日志按此天数清理。填 0 表示一直保留，产物由保留策略管理。"
      >
        <input
          type="number"
          name="logRetentionDays"
          min={0}
          max={3650}
          required={!system}
          defaultValue={values.logRetentionDays ?? ''}
          placeholder={placeholder('logRetentionDays')}
        />
      </Field>
    </div>
  );
}

export function executionChanges(form: FormData, initial: ProjectExecutionOverrides) {
  const changed: Record<string, string | number | null> = {};
  for (const key of keys) {
    const field = String(form.get(key) ?? '').trim();
    const value = !field
      ? null
      : key === 'defaultMaxParallelTargets' || key === 'logRetentionDays'
        ? Number(field)
        : field;
    if (value !== (initial[key] ?? null)) changed[key] = value;
  }
  return changed;
}

export function ProjectExecutionSettingsPanel({
  projectId,
  projectSlug,
  user,
}: {
  projectId: string;
  projectSlug: string;
  user: User;
}) {
  const path = '/projects/' + encodeURIComponent(projectId) + '/execution-settings';
  const resource = useResource<ProjectExecutionSettings>(path);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  const [saved, setSaved] = useState(false);
  const settings = resource.data;
  async function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (!settings || busy) return;
    const changed = executionChanges(new FormData(event.currentTarget), settings.overrides);
    setBusy(true);
    setError('');
    try {
      if (Object.keys(changed).length)
        await api(path, { method: 'PATCH', body: JSON.stringify(changed) });
      await resource.reload();
      setSaved(true);
    } catch (err) {
      setError(message(err));
    } finally {
      setBusy(false);
    }
  }
  return (
    <Section
      title="项目执行设置"
      subtitle={
        user.role === 'ADMIN'
          ? '留空或选择继承，将使用系统当前的设置。'
          : '可以查看当前生效值，管理员可修改项目设置。'
      }
    >
      <ErrorBanner error={resource.error} retry={resource.reload} />
      {resource.loading ? (
        <Loading />
      ) : (
        settings &&
        (user.role === 'ADMIN' ? (
          <form
            onSubmit={submit}
            onChange={() => setSaved(false)}
            className="form-body"
            key={JSON.stringify(settings.overrides)}
          >
            <ExecutionSettingsFields values={settings.overrides} system={settings.system} />
            <p className="field-note project-execution-path">
              项目工作目录 ·{' '}
              <code>{settings.effective.targetWorkspaceRoot + '/' + projectSlug}</code>
            </p>
            <ErrorBanner error={error} />
            <div className="heading-actions">
              <button type="submit" className="button primary" disabled={busy}>
                {busy ? '保存中…' : '保存项目设置'}
              </button>
              <button
                type="reset"
                className="button secondary"
                disabled={busy}
                onClick={() => {
                  setSaved(false);
                  setError('');
                }}
              >
                放弃修改
              </button>
              {saved && <span role="status">设置已保存</span>}
            </div>
          </form>
        ) : (
          <>
            {keys.map((key) => (
              <div key={key} className="setting-row">
                <span>{labels[key]}</span>
                <strong>{settingValue(key, settings.effective[key])}</strong>
                <span className="tag">
                  {settings.overrides[key] == null ? '继承系统' : '项目设置'}
                </span>
              </div>
            ))}
            <div className="setting-row project-execution-path">
              <span>项目工作目录</span>
              <strong className="mono">
                {settings.effective.targetWorkspaceRoot + '/' + projectSlug}
              </strong>
            </div>
          </>
        ))
      )}
    </Section>
  );
}
