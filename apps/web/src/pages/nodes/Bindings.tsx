import { useState, type FormEvent } from 'react';
import { ApiError, message, post } from '../../api';
import { Field, Form } from '../../components';
import { describeField } from './NodeFields';
import { useNodeImpact, type NodeImpact } from './NodeImpact';
import {
  refKey,
  reasonLabel,
  transportLabels,
  roleLabels,
  type Binding,
  type Capability,
  type Catalog,
  type Limit,
  type NodeDetail,
} from './model';

export function BindingList({ node, edit }: { node: NodeDetail; edit?: (item: Binding) => void }) {
  return (
    <div className="node-bindings">
      {!node.bindings.length && <p className="node-dim">尚无能力。管理员可添加已发布的能力。</p>}
      {node.bindings.map((b) => (
        <section key={b.id} className="node-binding">
          <div className="node-line">
            <strong>
              {b.name} v{b.version}
            </strong>
            <span className={'node-badge ' + (b.enabled && b.ready ? 'PUBLISHED' : '')}>
              {!b.enabled ? '已关闭' : b.ready ? '已就绪' : reasonLabel(b.reason) || '待配置'}
            </span>
          </div>
          <small>
            {b.id} · {b.source === 'TEMPLATE' ? '类型默认' : '实例添加'} ·{' '}
            {b.protocol && !Object.hasOwn(transportLabels, b.protocol)
              ? b.protocol
              : transportLabels[(b.protocol ?? b.adapter) as keyof typeof transportLabels]}{' '}
            · {roleLabels[b.permission]}
            {b.direction === 'ACTION'
              ? b.batch
                ? ' · 可批量'
                : ' · 仅单个'
              : ' · ' + b.intervalSeconds + ' 秒'}
          </small>
          {b.fields.length > 0 && (
            <div className="node-params">
              {b.fields.map((f) => (
                <span key={f.key}>
                  {f.label} · {describeField(f)}
                </span>
              ))}
            </div>
          )}
          {b.enabled && !b.ready && b.reason === 'NOT_CONFIGURED' && (
            <p className="node-dim">
              {b.adapter === 'SSH'
                ? '请检查服务器 SSH 凭据与主机指纹。'
                : b.direction === 'REPORT'
                  ? '请配置此节点的独立上报身份。'
                  : '请绑定受管网关和允许的操作。'}
            </p>
          )}
          <div className="node-actions">
            {edit && (
              <button
                type="button"
                className="text-button"
                aria-label={'配置 ' + b.name}
                onClick={() => edit(b)}
              >
                配置能力
              </button>
            )}
          </div>
        </section>
      ))}
    </div>
  );
}
export function BindingEditor({
  node,
  catalog,
  old,
  onClose,
  onSaved,
}: {
  node: NodeDetail;
  catalog: Catalog;
  old?: Binding;
  onClose: () => void;
  onSaved: (n: NodeDetail) => void;
}) {
  const options = catalog.capabilities.filter(
    (c) =>
      (c.state === 'PUBLISHED' || (old && refKey(c) === refKey(old))) &&
      c.builtin === (node.typeId === 'server') &&
      (old ? c.id === old.id : !node.bindings.some((b) => b.id === c.id)),
  );
  const [choice, setChoice] = useState(old ? refKey(old) : '');
  const cap = options.find((c) => refKey(c) === choice);
  const [enabled, setEnabled] = useState(old?.enabled ?? true);
  const [limits, setLimits] = useState<Record<string, Limit>>(old?.limits ?? {});
  const [interval, setInterval] = useState(String(old?.intervalSeconds ?? 300));
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  const [invalid, setInvalid] = useState('');
  const impact = useNodeImpact();
  function limit(key: string, change: Limit) {
    const next = { ...limits };
    const l = { ...next[key], ...change };
    if (l.min === undefined && l.max === undefined && !l.options?.length) delete next[key];
    else next[key] = l;
    setLimits(next);
  }
  async function save(e: FormEvent) {
    e.preventDefault();
    if (!cap || busy) return;
    setBusy(true);
    setError('');
    setInvalid('');
    const path = '/nodes/' + node.id;
    const body = {
      expectedRevision: node.revision,
      bindings: [
        {
          id: cap.id,
          version: cap.version,
          enabled,
          limits,
          ...(cap.direction === 'REPORT' ? { intervalSeconds: Number(interval) } : {}),
        },
      ],
    };
    try {
      const preview = await post<NodeImpact>(path + '/impact', body);
      const value = await impact.submit<NodeDetail>(
        path,
        { method: 'PATCH', body: JSON.stringify(body) },
        preview.changed && (preview.groups.length > 0 || preview.confirmationRequired)
          ? preview
          : undefined,
      );
      if (value) onSaved(value);
    } catch (e) {
      if (e instanceof ApiError && typeof e.details?.field === 'string')
        setInvalid(e.details.field);
      setError(
        message(e) +
          (e instanceof ApiError && e.status === 409 ? '。请返回并刷新节点后再核对。' : ''),
      );
    } finally {
      setBusy(false);
    }
  }
  return (
    <>
      {impact.dialog}
      <Form
        onSubmit={save}
        error={error}
        onCancel={onClose}
        busy={busy}
        submit="保存能力"
        submitDisabled={!cap}
      >
        <h3>
          {old ? '配置能力' : '添加能力'} · {node.name}
        </h3>
        <Field label="能力版本" required>
          <select
            required
            aria-label="能力版本"
            value={choice}
            onChange={(e) => {
              setChoice(e.target.value);
              setLimits(old && refKey(old) === e.target.value ? old.limits : {});
              setInvalid('');
            }}
          >
            <option value="">选择已发布的能力</option>
            {options.map((c) => (
              <option key={refKey(c)} value={refKey(c)}>
                {c.name} v{c.version} · {transportLabels[c.adapter]}
              </option>
            ))}
          </select>
        </Field>
        {!options.length && <p>暂无兼容能力，请先到「类型与能力」发布新定义。</p>}
        {cap && (
          <>
            <label className="checkbox-row">
              <input
                type="checkbox"
                checked={enabled}
                disabled={!old}
                onChange={(e) => setEnabled(e.target.checked)}
              />
              在此节点启用
            </label>
            <p className="node-note">
              {roleLabels[cap.permission]} ·{' '}
              {cap.batch ? '允许整组控制' : cap.direction === 'REPORT' ? '仅上报' : '仅单个节点'}
              。本次修改仅作用于「{node.name}」。
            </p>
            {old && old.version !== cap.version && (
              <p role="status">
                将由 v{old.version} 更改为 v{cap.version}，请重新核对参数限制及网关绑定。
              </p>
            )}
            {cap.direction === 'REPORT' && (
              <Field label="期望上报间隔（秒）" required>
                <input
                  type="number"
                  min={1}
                  max={86400}
                  value={interval}
                  required
                  onChange={(e) => setInterval(e.target.value)}
                />
              </Field>
            )}
            {!cap.builtin && <Limits cap={cap} limits={limits} update={limit} invalid={invalid} />}
          </>
        )}
      </Form>
    </>
  );
}
function Limits({
  cap,
  limits,
  update,
  invalid,
}: {
  cap: Capability;
  limits: Record<string, Limit>;
  update: (k: string, v: Limit) => void;
  invalid: string;
}) {
  return (
    <>
      {cap.fields.map((f) => {
        if (!['integer', 'number', 'enum'].includes(f.type)) return null;
        const l = limits[f.key] ?? {};
        return (
          <fieldset key={f.key} className="node-field-box">
            <legend>
              {f.label} · {describeField(f)}
            </legend>
            {f.type === 'enum' ? (
              <>
                <p>留空表示允许所有选项</p>
                {f.options?.map((o) => (
                  <label key={o} className="checkbox-row">
                    <input
                      type="checkbox"
                      checked={l.options?.includes(o) ?? false}
                      onChange={(e) =>
                        update(f.key, {
                          options: e.target.checked
                            ? [...(l.options ?? []), o]
                            : l.options?.filter((v) => v !== o),
                        })
                      }
                    />
                    {o}
                  </label>
                ))}
              </>
            ) : (
              <div className="node-field-grid">
                {(['min', 'max'] as const).map((k) => (
                  <Field key={k} label={k === 'min' ? '实例最小值' : '实例最大值'}>
                    <input
                      type="number"
                      min={k === 'min' ? f.min : (l.min ?? f.min)}
                      max={k === 'max' ? f.max : (l.max ?? f.max)}
                      step={f.type === 'integer' ? 1 : 'any'}
                      aria-invalid={invalid === f.key}
                      placeholder={String(f[k] ?? '继承定义')}
                      value={l[k] ?? ''}
                      onChange={(e) =>
                        update(f.key, {
                          [k]: e.target.value === '' ? undefined : e.target.valueAsNumber,
                        })
                      }
                    />
                  </Field>
                ))}
              </div>
            )}
          </fieldset>
        );
      })}
    </>
  );
}
