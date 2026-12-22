import { useState } from 'react';
import type { NodeActionPolicy } from '../../models';
import { Field, Form } from '../../components';
import { ValueFields, defaultsOf } from './NodeFields';
import { refKey, type Capability, type Values } from './model';

export type ActionDraft = {
  capability: { key: string; version: number };
  parameters: Values;
  policy: NodeActionPolicy;
};
export function ActionInputs({
  initial,
  actions,
  group,
  dynamic,
  busy,
  error,
  invalid,
  onCancel,
  onPreview,
}: {
  initial?: ActionDraft;
  actions: Capability[];
  group: boolean;
  dynamic?: boolean;
  busy: boolean;
  error: string;
  invalid?: string;
  onCancel: () => void;
  onPreview: (a: Capability, message: ActionDraft) => void;
}) {
  const [key, setKey] = useState(
    initial ? initial.capability.key + '@' + initial.capability.version : refKey(actions[0]),
  );
  const cap = actions.find((a) => refKey(a) === key) ?? actions[0];
  const [params, setParams] = useState(() => initial?.parameters ?? defaultsOf(cap.fields));
  const [mode, setMode] = useState(
    initial?.policy.strategy === 'BATCHED'
      ? 'batched'
      : initial?.policy.strategy === 'SEQUENTIAL'
        ? 'sequential'
        : 'parallel',
  );
  const [canary, setCanary] = useState(initial?.policy.canary ?? true);
  const [batch, setBatch] = useState(String(initial?.policy.batchSize ?? 5));
  const [percent, setPercent] = useState(String(initial?.policy.successPercent ?? 100));
  const parallel = mode !== 'sequential';
  const batched = group && !cap.builtin && mode === 'batched';
  const [stop, setStop] = useState(initial?.policy.failurePolicy === 'STOP');
  const [count, setCount] = useState(String(initial?.policy.maxParallel ?? 4));
  const [timeout, setTimeout] = useState(
    String(
      initial?.policy.receiptTimeoutSeconds ?? Math.min(30, cap.policy?.timeoutSeconds ?? 300),
    ),
  );
  const device = !cap.builtin;
  return (
    <Form
      busy={busy}
      error={error}
      submit="预览执行范围"
      onCancel={onCancel}
      onSubmit={(event) => {
        event.preventDefault();
        const policy: NodeActionPolicy = {
          strategy: batched ? 'BATCHED' : group && parallel ? 'PARALLEL' : 'SEQUENTIAL',
          failurePolicy: group && (!parallel || batched) && stop ? 'STOP' : 'CONTINUE',
          ...(batched ? { canary, batchSize: Number(batch), successPercent: Number(percent) } : {}),
          maxParallel: group && parallel ? Number(count) : 1,
          ...(device ? { receiptTimeoutSeconds: Number(timeout) } : {}),
        };
        onPreview(cap, {
          capability: { key: cap.id, version: cap.version },
          parameters: params,
          policy,
        });
      }}
    >
      <Field
        label="执行动作"
        required
        hint={
          dynamic
            ? '列出可用的批量动作，预览时核对所选范围。'
            : group
              ? '仅列出全组已就绪的共同批量动作。'
              : '只对当前节点生效。'
        }
      >
        <select
          aria-label="执行动作"
          value={refKey(cap)}
          onChange={(e) => {
            const next = actions.find((a) => refKey(a) === e.target.value)!;
            setKey(refKey(next));
            setParams(defaultsOf(next.fields));
            setTimeout(String(Math.min(30, next.policy?.timeoutSeconds ?? 300)));
          }}
        >
          {actions.map((a) => (
            <option key={refKey(a)} value={refKey(a)}>
              {a.name} · v{a.version}
            </option>
          ))}
        </select>
      </Field>
      <ValueFields fields={cap.fields} values={params} change={setParams} invalid={invalid} />
      <div className="node-field-grid">
        {group && (
          <>
            <Field label="执行方式">
              <select value={mode} onChange={(e) => setMode(e.target.value)}>
                <option value="parallel">并行，失败后继续</option>
                <option value="sequential">按顺序串行</option>
                {device && <option value="batched">分批放行</option>}
              </select>
            </Field>
            {batched && (
              <>
                <Field label="首台验证">
                  <select
                    value={canary ? 'yes' : 'no'}
                    onChange={(e) => setCanary(e.target.value === 'yes')}
                  >
                    <option value="yes">先验证第一台</option>
                    <option value="no">从第一批开始</option>
                  </select>
                </Field>
                <Field label="每批数量">
                  <input
                    type="number"
                    min={1}
                    max={100}
                    required
                    value={batch}
                    onChange={(e) => setBatch(e.target.value)}
                  />
                </Field>
                <Field label="放行成功率（%）" hint="按本批计划数计算，遇错停止时以停止策略为准。">
                  <input
                    type="number"
                    min={1}
                    max={100}
                    required
                    value={percent}
                    onChange={(e) => setPercent(e.target.value)}
                  />
                </Field>
              </>
            )}
            {parallel && (
              <Field label="最大并发">
                <input
                  type="number"
                  min={1}
                  max={device ? 10 : 100}
                  required
                  value={count}
                  onChange={(e) => setCount(e.target.value)}
                />
              </Field>
            )}{' '}
            {(!parallel || batched) && (
              <Field label="失败时">
                <select
                  value={stop ? 'stop' : 'continue'}
                  onChange={(e) => setStop(e.target.value === 'stop')}
                >
                  <option value="continue">
                    {batched ? '完成本批再判断成功率' : '继续后续节点'}
                  </option>
                  <option value="stop">停止后续节点</option>
                </select>
              </Field>
            )}
          </>
        )}
        {device && (
          <Field
            label="回执时限（秒）"
            hint={'1 至 ' + (cap.policy?.timeoutSeconds ?? 300) + ' 秒。超时后需要核实设备状态。'}
          >
            <input
              type="number"
              required
              min={1}
              max={cap.policy?.timeoutSeconds ?? 300}
              value={timeout}
              onChange={(e) => setTimeout(e.target.value)}
            />
          </Field>
        )}
      </div>
    </Form>
  );
}
