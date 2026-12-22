import { useState } from 'react';
import { api, message, post, remove, useResource } from '../../api';
import { Confirm, ErrorBanner, Field, Loading, RefreshButton } from '../../components';
import './property-rules.css';

type Attribute = { key: string; label: string; type: string; unit?: string };
type Condition = {
  field: string;
  mode: 'HIGH' | 'LOW' | 'CHANGE';
  threshold?: number;
  recovery?: number;
  durationSeconds: number;
  reminderSeconds: number;
  reentrySeconds: number;
};
type Cursor = {
  status: string;
  reason: string;
  active: boolean;
  cycle: number;
  observedAt?: number;
  since?: number;
  nextAt?: number;
  lastEvent?: string;
  lastEventAt?: number;
  messageId?: string;
};
type Rule = {
  id: string;
  revision: number;
  enabled: boolean;
  condition: Condition;
  states: { nodeId: string; name: string; window: Cursor }[];
};
const reasons: Record<string, string> = {
  CREATED: '等待首个新样本',
  REVISION: '规则已变更，重新计时',
  DISABLED: '已停用',
  GAP: '超过两个采样周期未收到有效数据',
  GAP_RESTART: '断报后重新计时',
  HISTORICAL: '忽略历史补传',
  RETAINED: '忽略保留快照',
  CLOCK_SKEW: '采样时间超前',
  STALE: '过期样本',
  BAD: '质量不合格',
  UNCERTAIN: '质量不确定',
  MISSING: '快照缺少此字段',
  CLEARED: '已显式清除',
  REVOKED: '授权已失效',
  IN_RANGE: '未超限',
  INTERRUPTED: '越界时长不足，计时归零',
  DURATION: '持续时间未满',
  HYSTERESIS: '尚未越过恢复阈值',
  REENTRY: '等待重入间隔结束',
  SUSTAINED: '已达到持续时间',
  ALREADY_ACTIVE: '本周期已触发',
  REMINDER_WAIT: '未到提醒时间',
  REMINDER_DUE: '已发出提醒',
  RECOVERED: '已恢复',
  BASELINE: '已记录基准值',
  UNCHANGED: '值未变化',
  CHANGED: '变化已确认',
};
const labels: Record<string, string> = {
  ACTIVE: '告警中',
  NORMAL: '正常',
  UNKNOWN: '待确认',
  PENDING: '计时中',
  DISABLED: '停用',
};
const stamp = (n: number) => new Date(n).toLocaleString();
const numeric = (f: Attribute) => f.type === 'number' || f.type === 'integer';

function ConditionEditor({
  fields,
  rule,
  busy,
  save,
  cancel,
}: {
  fields: Attribute[];
  rule?: Rule;
  busy: boolean;
  save: (c: Condition) => void;
  cancel: () => void;
}) {
  const current = rule?.condition;
  const [key, setKey] = useState(current?.field ?? fields[0].key);
  const [mode, setMode] = useState<Condition['mode']>(
    current?.mode ?? (numeric(fields[0]) ? 'HIGH' : 'CHANGE'),
  );
  const f = fields.find((x) => x.key === key) ?? fields[0];
  return (
    <form
      className="property-condition"
      onSubmit={(e) => {
        e.preventDefault();
        const data = new FormData(e.currentTarget);
        const value = (s: string) => Number(data.get(s));
        save({
          field: key,
          mode,
          ...(mode !== 'CHANGE'
            ? { threshold: value('threshold'), recovery: value('recovery') }
            : {}),
          durationSeconds: value('duration'),
          reminderSeconds: value('reminder'),
          reentrySeconds: value('reentry'),
        });
      }}
    >
      <Field label="属性字段">
        <select
          value={key}
          onChange={(e) => {
            setKey(e.target.value);
            const field = fields.find((x) => x.key === e.target.value);
            if (field && !numeric(field)) setMode('CHANGE');
          }}
        >
          {fields.map((x) => (
            <option key={x.key} value={x.key}>
              {x.label} · {x.key} {x.unit}
            </option>
          ))}
        </select>
      </Field>
      <Field label="判断方式">
        <select value={mode} onChange={(e) => setMode(e.target.value as Condition['mode'])}>
          {numeric(f) && (
            <>
              <option value="HIGH">高于阈值</option>
              <option value="LOW">低于阈值</option>
            </>
          )}
          <option value="CHANGE">属性值变化</option>
        </select>
      </Field>
      {mode !== 'CHANGE' && (
        <>
          <Field label="触发阈值">
            <input
              type="number"
              name="threshold"
              required
              step="any"
              defaultValue={current?.threshold}
            />
          </Field>
          <Field label={mode === 'HIGH' ? '低于此值恢复' : '高于此值恢复'}>
            <input
              type="number"
              name="recovery"
              required
              step="any"
              defaultValue={current?.recovery}
            />
          </Field>
        </>
      )}
      <Field label="持续时间（秒）">
        <input
          type="number"
          name="duration"
          min={0}
          max={604800}
          required
          defaultValue={current?.durationSeconds ?? 180}
        />
      </Field>
      {mode !== 'CHANGE' && (
        <Field label="重复提醒（秒）">
          <input
            type="number"
            name="reminder"
            min={0}
            max={2592000}
            required
            defaultValue={current?.reminderSeconds ?? 1800}
          />
        </Field>
      )}
      <Field label="重入间隔（秒）">
        <input
          type="number"
          name="reentry"
          min={0}
          max={2592000}
          required
          defaultValue={current?.reentrySeconds ?? 0}
        />
      </Field>
      <p>
        只判断新鲜样本。持续时间为 0 时立即判断，
        {mode === 'CHANGE' ? '首个样本作为基准。' : '提醒为 0 时不重复发送。'}重入间隔限制
        {mode === 'CHANGE' ? '连续变化' : '恢复后的下一次触发'}。
        {rule && '保存后所有成员重新计时。'}
      </p>
      <div className="fact-tools">
        <button className="button" disabled={busy}>
          {rule ? '保存规则' : '创建并启用'}
        </button>
        <button className="button secondary" type="button" onClick={cancel} disabled={busy}>
          取消
        </button>
      </div>
    </form>
  );
}

function summary(c: Condition, fields: Attribute[]) {
  const f = fields.find((x) => x.key === c.field);
  const unit = f?.unit ?? '';
  const high = c.mode === 'HIGH';
  return (
    (f?.label ?? c.field) +
    (c.mode === 'CHANGE'
      ? '发生变化'
      : (high ? ' > ' : ' < ') +
        c.threshold +
        unit +
        '，' +
        (high ? '低于 ' : '高于 ') +
        c.recovery +
        unit +
        ' 恢复')
  );
}

export function PropertyRules({ url }: { url: string }) {
  const [open, setOpen] = useState(false);
  const list = useResource<{ items: Rule[]; fields: Attribute[] }>(open ? url : null, 15000);
  const [editing, setEditing] = useState<Rule | 'new'>();
  const [deleting, setDeleting] = useState<Rule>();
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  const { fields = [], items = [] } = list.data ?? {};
  async function change(rule?: Rule, condition?: Condition, enabled = true) {
    setBusy(true);
    setError('');
    try {
      if (!rule) await post(url, { condition, enabled });
      else if (!condition) await remove(url + '/' + rule.id);
      else
        await api(url + '/' + rule.id, {
          method: 'PUT',
          body: JSON.stringify({ enabled, condition, expectedRevision: rule.revision }),
        });
      setEditing(undefined);
      setDeleting(undefined);
      await list.reload();
    } catch (e) {
      setError(message(e));
    } finally {
      setBusy(false);
    }
  }
  return (
    <section className="property-rules" aria-label="属性触发规则">
      <button
        type="button"
        className="text-button"
        aria-expanded={open}
        onClick={() => setOpen(!open)}
      >
        属性触发规则
      </button>
      {open && (
        <>
          <div className="fact-tools">
            <button
              type="button"
              className="button secondary"
              disabled={!!editing || !fields.length || busy}
              onClick={() => {
                setEditing('new');
                setError('');
              }}
            >
              新建规则
            </button>
            <RefreshButton onClick={list.reload} />
          </div>
          <ErrorBanner error={error || list.error} />
          {list.loading && <Loading />}
          {editing && fields.length > 0 && (
            <ConditionEditor
              key={editing === 'new' ? 'new' : editing.id}
              fields={fields}
              rule={editing === 'new' ? undefined : editing}
              busy={busy}
              save={(c) =>
                void (editing === 'new'
                  ? change(undefined, c)
                  : change(editing, c, editing.enabled))
              }
              cancel={() => {
                setEditing(undefined);
                setError('');
              }}
            />
          )}
          {!items.length && !editing && !list.loading && (
            <p>暂无规则。每个成员独立计时，只有满足条件才产生事件。</p>
          )}
          {items.map((r) => (
            <article key={r.id}>
              <strong>{summary(r.condition, fields)}</strong>
              <small>
                修订 {r.revision} · {r.enabled ? '启用' : '停用'} · 持续{' '}
                {r.condition.durationSeconds} 秒 ·{' '}
                {r.condition.reminderSeconds
                  ? '每 ' + r.condition.reminderSeconds + ' 秒提醒'
                  : '不重复提醒'}{' '}
                · 重入间隔 {r.condition.reentrySeconds} 秒
              </small>
              <small>规则编号 {r.id}</small>
              <div className="fact-tools">
                <button
                  className="text-button"
                  disabled={busy || !!editing}
                  onClick={() => setEditing(r)}
                >
                  编辑规则
                </button>
                <button
                  className="text-button"
                  disabled={busy || !!editing}
                  onClick={() => void change(r, r.condition, !r.enabled)}
                >
                  {r.enabled ? '停用规则' : '启用规则'}
                </button>
                {!r.enabled && (
                  <button
                    className="text-button"
                    disabled={busy || !!editing}
                    onClick={() => setDeleting(r)}
                  >
                    删除规则
                  </button>
                )}
              </div>
              <details open={r.states.length < 4}>
                <summary>成员状态（{r.states.length}）</summary>
                {r.states.map(({ nodeId, name, window: w }) => (
                  <div key={nodeId} className="property-member">
                    <span>
                      {name} · {labels[w.status]} · {reasons[w.reason] ?? w.reason}
                    </span>
                    <small>
                      周期 {w.cycle}
                      {w.active ? '（未恢复）' : ''}
                      {w.since ? ' · 持续起点 ' + stamp(w.since) : ''}
                      {w.nextAt ? ' · 下次检查 ' + stamp(w.nextAt) : ''}
                    </small>
                    {w.observedAt && (
                      <small>
                        最近采样 {stamp(w.observedAt)} · {w.messageId}
                      </small>
                    )}
                    {w.lastEventAt && (
                      <small>
                        上次事件 {w.lastEvent} · {stamp(w.lastEventAt)}
                      </small>
                    )}
                  </div>
                ))}
              </details>
            </article>
          ))}
          {deleting && (
            <Confirm
              title="删除属性规则"
              description="将删除该规则的成员计时状态，保留已生成的事件。"
              onClose={() => setDeleting(undefined)}
              onConfirm={() => void change(deleting)}
              busy={busy}
              error={error}
              destructive
            />
          )}
        </>
      )}
    </section>
  );
}
