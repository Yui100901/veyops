import { useState } from 'react';
import { message, post, remove, useResource } from '../../api';
import { ErrorBanner, Field } from '../../components';
import type { Binding } from '../nodes/model';
import { levels, outcome } from './log-model';
type Spec = {
  name: string;
  pattern: string;
  capability: { id: string; version: number };
  output: 'PROPERTY' | 'EVENT';
  level?: string;
  field?: string;
  eventType?: string;
  typeVersion?: number;
  severity?: string;
};
type Rule = { id: string; version: number; spec: Spec };
type Preview = { sample: string; result: { status: string; reason?: string; value?: unknown } };

export function LogRules({
  url,
  modules,
  service,
  bindings = [],
}: {
  url: string;
  service: boolean;
  modules: string[];
  bindings?: Binding[];
}) {
  const [open, setOpen] = useState(false);
  const rules = useResource<{ items: Rule[] }>(open ? url : null);
  const caps = bindings.filter(
    (b) => b.direction === 'REPORT' && b.enabled && b.state === 'PUBLISHED',
  );
  const [edit, setEdit] = useState<Rule>();
  const [cap, setCap] = useState(caps[0]?.id ?? '');
  const active = caps.find((c) => c.id === cap);
  const [property, setProperty] = useState(false);
  const [preview, setPreview] = useState<Preview>();
  const [error, setError] = useState('');
  const [feedback, setFeedback] = useState('');
  const [busy, setBusy] = useState(false);
  const [key, setKey] = useState(0);
  const canEmit = modules.includes('events');
  const canReport =
    !!active && active.policy?.reportMode === 'DELTA' && modules.includes('telemetry');
  const output = canReport && (property || !canEmit) ? 'PROPERTY' : 'EVENT';
  function reset(rule?: Rule) {
    setEdit(rule);
    setCap(rule?.spec.capability.id ?? caps[0]?.id ?? '');
    setProperty(rule?.spec.output === 'PROPERTY');
    setKey((k) => k + 1);
    setPreview(undefined);
  }
  async function run(action: () => Promise<void>) {
    if (busy) return;
    setError('');
    setFeedback('');
    setBusy(true);
    try {
      await action();
    } catch (e) {
      setError(message(e));
    } finally {
      setBusy(false);
    }
  }
  const removeRule = (r: Rule) =>
    run(async () => {
      await remove(url + '/' + r.id);
      reset();
      await rules.reload();
      setFeedback('规则已停用');
    });
  const replay = (r: Rule) =>
    run(async () => {
      const v = await post<{ queued: number }>(url + '/' + r.id + '/replay', {
        version: r.version,
        limit: 100,
      });
      setFeedback('已加入历史回放 ' + v.queued + ' 条，不触发实时操作');
    });
  function submit(data: FormData, save: boolean) {
    const read = (k: string) => String(data.get(k) || '').trim();
    const spec: Spec = {
      name: read('name'),
      level: read('level'),
      pattern: String(data.get('pattern')),
      capability: service ? { id: '', version: 0 } : { id: cap, version: active?.version ?? 0 },
      output,
      ...(output === 'PROPERTY'
        ? { field: read('field') }
        : {
            eventType: read('eventType'),
            severity: read('severity'),
            typeVersion: Number(read('typeVersion')),
          }),
    };
    void run(async () => {
      if (!save) {
        setPreview(
          await post<Preview>(url + '/preview', {
            spec,
            sample: read('sample'),
            sampleLevel: read('sampleLevel'),
          }),
        );
        return;
      }
      await post(url, { spec, ...(edit ? { id: edit.id, expectedVersion: edit.version } : {}) });
      reset();
      await rules.reload();
      setFeedback('提取规则已发布');
    });
  }
  return (
    <div className="log-rules">
      <button
        type="button"
        className="text-button"
        onClick={() => setOpen(!open)}
        aria-expanded={open}
      >
        日志提取规则
      </button>
      {open && (
        <>
          <ErrorBanner error={error || rules.error} />
          {feedback && <span role="status">{feedback}</span>}
          {rules.data?.items.map((r) => (
            <div className="log-controls" key={r.id}>
              <span>
                {r.spec.name} v{r.version} · {r.spec.field || r.spec.eventType}
              </span>
              <button className="text-button" type="button" onClick={() => reset(r)}>
                修订
              </button>
              <button
                className="text-button"
                type="button"
                disabled={busy}
                onClick={() => void replay(r)}
              >
                回放最近 100 条
              </button>
              <button
                className="text-button"
                type="button"
                disabled={busy}
                onClick={() => void removeRule(r)}
              >
                停用规则
              </button>
            </div>
          ))}
          {!service && !caps.length ? (
            <small>请先绑定上报能力。</small>
          ) : (
            <form
              key={key}
              className="log-rule-form"
              onChange={() => setPreview(undefined)}
              onSubmit={(e) => {
                e.preventDefault();
                submit(
                  new FormData(e.currentTarget),
                  (e.nativeEvent as SubmitEvent).submitter?.getAttribute('value') === 'save',
                );
              }}
            >
              <strong>{edit ? '修订 ' + edit.spec.name : '新建规则'}</strong>
              <Field label="规则名称">
                <input name="name" maxLength={80} required defaultValue={edit?.spec.name} />
              </Field>
              {!service && (
                <Field label="来源能力">
                  <select value={cap} onChange={(e) => setCap(e.target.value)}>
                    {caps.map((c) => (
                      <option key={c.id} value={c.id}>
                        {c.name} v{c.version}
                      </option>
                    ))}
                  </select>
                </Field>
              )}
              <Field label="匹配级别">
                <select name="level" defaultValue={edit?.spec.level ?? ''}>
                  <option value="">不限级别</option>
                  {levels.map((l) => (
                    <option key={l}>{l}</option>
                  ))}
                </select>
              </Field>
              {canEmit || canReport ? (
                <>
                  <Field label="输出类型">
                    <select
                      value={output}
                      onChange={(e) => setProperty(e.target.value === 'PROPERTY')}
                    >
                      {canEmit && <option value="EVENT">资源事件</option>}
                      {canReport && <option value="PROPERTY">增量属性</option>}
                    </select>
                  </Field>
                  {output === 'PROPERTY' ? (
                    <Field label="写入属性">
                      <select name="field" defaultValue={edit?.spec.field}>
                        {active?.fields.map((f) => (
                          <option value={f.key} key={f.key}>
                            {f.label} · {f.key}
                          </option>
                        ))}
                      </select>
                    </Field>
                  ) : (
                    <>
                      <Field label="声明事件类型">
                        <input
                          name="eventType"
                          required
                          defaultValue={edit?.spec.eventType ?? 'log.connection'}
                        />
                      </Field>
                      <Field label="事件版本">
                        <input
                          type="number"
                          name="typeVersion"
                          min={1}
                          max={1000000}
                          required
                          defaultValue={edit?.spec.typeVersion ?? 1}
                        />
                      </Field>
                      <Field label="输出等级">
                        <select name="severity" defaultValue={edit?.spec.severity ?? 'WARNING'}>
                          <option value="INFO">信息</option>
                          <option value="WARNING">警告</option>
                          <option value="ERROR">故障</option>
                          <option value="RECOVERY">恢复</option>
                        </select>
                      </Field>
                    </>
                  )}
                  <Field
                    label="匹配表达式"
                    hint={
                      output === 'PROPERTY'
                        ? '使用一对括号捕获属性值，如 temp=([0-9.]+)'
                        : '使用不含捕获组的 RE2 表达式，如 connection failed'
                    }
                  >
                    <input
                      name="pattern"
                      required
                      maxLength={256}
                      defaultValue={edit?.spec.pattern}
                    />
                  </Field>
                  <Field label="样例级别">
                    <select name="sampleLevel" defaultValue="INFO">
                      {levels.map((l) => (
                        <option key={l}>{l}</option>
                      ))}
                    </select>
                  </Field>
                  <Field label="样例日志">
                    <input name="sample" placeholder="输入一行待验证的文本" />
                  </Field>
                  <div className="log-controls">
                    <button
                      value="preview"
                      type="submit"
                      disabled={busy}
                      className="button secondary"
                    >
                      预览提取
                    </button>
                    <button type="submit" value="save" disabled={busy} className="button primary">
                      发布规则
                    </button>
                    {edit && (
                      <button type="button" className="text-button" onClick={() => reset()}>
                        取消修订
                      </button>
                    )}
                  </div>
                  {preview && (
                    <output>
                      {outcome[preview.result.status]}{' '}
                      {preview.result.value != null
                        ? String(preview.result.value)
                        : preview.result.reason}{' '}
                      · {preview.sample}
                    </output>
                  )}
                </>
              ) : (
                <small>请启用事件模块或选择增量上报能力。</small>
              )}
            </form>
          )}
        </>
      )}
    </div>
  );
}
