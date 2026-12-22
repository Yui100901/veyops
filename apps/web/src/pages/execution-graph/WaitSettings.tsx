import { useState } from 'react';
import { formatTime, message, post } from '../../api';
import { Field, ErrorBanner } from '../../components';
import {
  effectiveNodeType,
  type Confirmation,
  type GraphNode,
  type Iteration,
} from './execution-graph-definition';
import { useStepCatalog } from './StepProvider';

const ops = { EQ: '等于', NE: '不等于', GT: '大于', GTE: '大于等于', LT: '小于', LTE: '小于等于' };
const choices = { CONFIRM: '确认', REJECT: '拒绝', CANCEL: '取消确认', TIMEOUT: '超时' };
type Patch = (fields: Partial<GraphNode>) => void;
export function WaitSettings({ node, patch }: { node: GraphNode; patch?: Patch }) {
  const catalog = useStepCatalog();
  const c = node.confirmation;
  if (effectiveNodeType(node) === 'CONFIRM' && c) {
    const edit = (change: Partial<Confirmation>) => patch?.({ confirmation: { ...c, ...change } });
    return (
      <fieldset className="graph-fields" disabled={!patch}>
        <legend>人工确认</legend>
        <p className="field-note">决定仅选择本步骤的出口，受保护环境仍需独立审批。</p>
        <Field label="确认事项">
          <textarea
            maxLength={500}
            value={c.prompt}
            onChange={(e) => edit({ prompt: e.target.value })}
          />
        </Field>
        <Field label="处理角色">
          <select
            value={c.role}
            onChange={(e) => edit({ role: e.target.value as Confirmation['role'] })}
          >
            <option value="ADMIN">管理员</option>
            <option value="OPERATOR">管理员和操作员</option>
          </select>
        </Field>
        <Field
          label="限指定用户 ID（可选）"
          hint="按行填写，最多 20 人。提交时再次核对角色和账号状态。"
        >
          <textarea
            defaultValue={c.userIds?.join('\n')}
            onChange={(e) =>
              edit({
                userIds: e.target.value.trim() ? e.target.value.trim().split(/\s+/) : undefined,
              })
            }
          />
        </Field>
        <label className="checkbox">
          <input
            type="checkbox"
            checked={!!c.independent}
            onChange={(e) => edit({ independent: e.target.checked })}
          />
          由发起人以外的账号处理
        </label>
        <Field label="等待时限（秒）">
          <input
            type="number"
            min="1"
            max="604800"
            value={c.timeoutSeconds}
            onChange={(e) => edit({ timeoutSeconds: Number(e.target.value) })}
          />
        </Field>
        <p className="field-note">
          连接确认、拒绝、超时和取消确认四个出口。取消整条执行链会停止后续操作。
        </p>
      </fieldset>
    );
  }
  const it = node.iteration;
  if (!it) return null;
  const edit = (change: Partial<Iteration>) => patch?.({ iteration: { ...it, ...change } });
  const probes =
    catalog.data?.steps?.filter(
      (s) =>
        s.editor === 'FIELDS' &&
        s.effect === 'NONE' &&
        !s.unavailable &&
        s.inputs.some((f) => f.key === 'value') &&
        s.outputs.some((f) => f.key === 'value'),
    ) ?? [];
  const probe = probes.find((s) => s.type === it.probe.type && s.version === it.probe.stepVersion);
  const kind = probe?.inputs.find((f) => f.key === 'value')?.type;
  return (
    <fieldset className="graph-fields" disabled={!patch}>
      <legend>有界检查</legend>
      <p className="field-note">
        每轮读取一项，条件满足即结束。请在开始节点设置整链时限，并连接满足与达到上限两个出口。
      </p>
      <Field label="只读检查">
        <select
          value={it.probe.type}
          onChange={(e) => {
            const p = probes.find((x) => x.type === e.target.value);
            if (p)
              edit({
                probe: { type: p.type, stepVersion: p.version },
                key: 'value',
                op: 'EQ',
                value: '',
                items: undefined,
              });
          }}
        >
          {!probe && (
            <option disabled value={it.probe.type}>
              {it.probe.type}
            </option>
          )}
          {probes.map((p) => (
            <option key={p.type} value={p.type}>
              {p.label}列表
            </option>
          ))}
        </select>
      </Field>
      <Field label="迭代列表" hint="每行一项，布尔值填写 true 或 false。">
        <textarea
          key={it.probe.type}
          rows={4}
          defaultValue={it.items?.join('\n')}
          onChange={(e) => {
            const items = e.target.value
              .split('\n')
              .map((v) =>
                kind === 'NUMBER' && v.trim() && Number.isFinite(Number(v))
                  ? Number(v)
                  : kind === 'BOOLEAN' && ['true', 'false'].includes(v)
                    ? v === 'true'
                    : v,
              );
            edit({ items, maxAttempts: items.length });
          }}
        />
      </Field>
      <Field label="比较方式">
        <select value={it.op} onChange={(e) => edit({ op: e.target.value as Iteration['op'] })}>
          {Object.entries(ops)
            .filter(([op]) => kind === 'NUMBER' || op === 'EQ' || op === 'NE')
            .map(([op, name]) => (
              <option key={op} value={op}>
                {name}
              </option>
            ))}
        </select>
      </Field>
      <Field label="退出值">
        <input
          type={kind === 'NUMBER' ? 'number' : 'text'}
          step="any"
          maxLength={500}
          value={it.value}
          onChange={(e) => edit({ value: e.target.value })}
        />
      </Field>
      <Field label="最大次数" hint="1 到 20 次，使用列表时与项数一致。">
        <input
          type="number"
          min={1}
          max={20}
          value={it.maxAttempts}
          onChange={(e) => edit({ maxAttempts: Number(e.target.value) })}
        />
      </Field>
      <Field label="检查间隔（秒）">
        <input
          type="number"
          min={1}
          max={3600}
          value={it.intervalSeconds}
          onChange={(e) => edit({ intervalSeconds: Number(e.target.value) })}
        />
      </Field>
    </fieldset>
  );
}
type Entry = {
  nodeId: string;
  canConfirm?: boolean;
  status: string;
  output?: Record<string, unknown>;
};
export function WaitReceipt({
  node,
  entry,
  path,
  reload,
}: {
  node: GraphNode;
  entry: Entry;
  path: string;
  reload: () => Promise<void>;
}) {
  const [reason, setReason] = useState('');
  const [sending, setSending] = useState(false);
  const [error, setError] = useState('');
  const out = entry.output;
  if (!out) return null;
  async function decide(decision: string) {
    if (!reason.trim() || sending) return;
    setSending(true);
    setError('');
    try {
      await post(path + '/nodes/' + encodeURIComponent(entry.nodeId) + '/confirm', {
        reason,
        decision,
        expectedScopeHash: out?.scopeHash,
      });
    } catch (e) {
      setError(message(e));
    } finally {
      await reload();
      setSending(false);
    }
  }
  const rounds = out.rounds as
    | { number: number; at: number; quality: string; matched: boolean; value?: unknown }[]
    | undefined;
  if (rounds)
    return (
      <section className="graph-fields">
        <strong>
          已检查 {rounds.length} / {node.iteration?.maxAttempts} 次
        </strong>
        <ol>
          {rounds.map((r) => (
            <li key={r.number}>
              {formatTime(r.at)} · {String(r.value ?? r.quality)} ·{' '}
              {r.matched ? '已满足' : '未满足'}
            </li>
          ))}
        </ol>
        {entry.status === 'WAITING' && <p>下次检查 · {formatTime(Number(out.wakeAt))}</p>}
      </section>
    );
  const result = out.decision as keyof typeof choices | undefined;
  return (
    <section className="graph-fields">
      <strong>人工确认 · {node.confirmation?.prompt}</strong>
      {result ? (
        <p>
          {choices[result]} · {String(out.reason)} · {formatTime(Number(out.decidedAt))}
          {out.actorId ? ' · ' + String(out.actorId) : ''}
        </p>
      ) : (
        entry.status === 'WAITING' && (
          <>
            <p className="field-note">
              截止 {formatTime(Number(out.expiresAt))}。此决定仅用于流程分支，不能替代发布审批。
            </p>
            {entry.canConfirm ? (
              <>
                <Field label="处理依据">
                  <textarea
                    maxLength={500}
                    value={reason}
                    disabled={sending}
                    onChange={(e) => setReason(e.target.value)}
                  />
                </Field>
                <div className="row-actions">
                  {(['CONFIRM', 'REJECT', 'CANCEL'] as const).map((v) => (
                    <button
                      type="button"
                      key={v}
                      className={'button ' + (v === 'CONFIRM' ? 'primary' : 'secondary')}
                      disabled={sending || !reason.trim()}
                      onClick={() => void decide(v)}
                    >
                      {choices[v]}
                    </button>
                  ))}
                </div>
              </>
            ) : (
              <p className="field-note">等待有权限的人员处理。</p>
            )}
          </>
        )
      )}
      <ErrorBanner error={error} />
    </section>
  );
}
