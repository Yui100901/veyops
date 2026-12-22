import { Field } from '../../components';
import type { EntryParameter, RuntimeInput } from './simplified-flow';

const origins = {
  INPUT: '手动输入',
  DEFAULT: '入口默认值',
  VARIABLE: '普通变量',
  MAPPING: '触发规则固定值',
  OMITTED: '未提供',
};

function display(value: unknown) {
  if (value === undefined) return '未设置';
  return value === '' ? '空字符串' : String(value);
}

export function ParameterReceipt({ inputs }: { inputs?: RuntimeInput[] | null }) {
  if (!inputs?.length) return null;
  return (
    <section className="graph-fields">
      <h4>本次运行参数</h4>
      <ul className="execution-plan-list">
        {inputs.map(({ key, source, value }) => (
          <li key={key}>
            <code>{key}</code> · {origins[source]}
            {source !== 'OMITTED' && (
              <>
                {' '}
                ·{' '}
                <code style={{ whiteSpace: 'pre-wrap', overflowWrap: 'anywhere' }}>
                  {display(value)}
                </code>
              </>
            )}
          </li>
        ))}
      </ul>
    </section>
  );
}

export function needsParameter(p: EntryParameter, value: unknown) {
  if (value === undefined) return !!p.required && p.defaultValue === undefined && !p.useVariable;
  if (p.kind === 'BOOLEAN') return typeof value !== 'boolean';
  if (p.kind === 'NUMBER') return typeof value !== 'number' || !Number.isFinite(value);
  return (
    typeof value !== 'string' ||
    (!!p.required && !value.trim()) ||
    Array.from(value).length > (p.maxLength ?? 256) ||
    (p.kind === 'SELECT' && !p.options?.includes(value))
  );
}

export function ParameterControl({
  param: p,
  value,
  disabled,
  change,
}: {
  param: EntryParameter;
  value: unknown;
  disabled?: boolean;
  change: (next: string | boolean | number | undefined) => void;
}) {
  const fallback = p.useVariable
    ? '沿用普通变量'
    : p.defaultValue === undefined
      ? p.required
        ? '必填'
        : '可省略'
      : '默认值 · ' + display(p.defaultValue);
  const choices = p.kind === 'BOOLEAN' ? [true, false] : (p.options ?? []);
  const label = (p.label || p.key) + (p.required ? '（必填）' : '');
  const required = !!p.required && !p.useVariable && p.defaultValue === undefined;
  return (
    <div className="graph-fields">
      <Field label={label}>
        {p.kind === 'NUMBER' ? (
          <input
            type="number"
            step="any"
            aria-label={label}
            placeholder={fallback}
            disabled={disabled}
            required={required}
            value={typeof value === 'number' ? value : ''}
            onChange={(e) => change(e.target.value === '' ? undefined : e.target.valueAsNumber)}
          />
        ) : p.kind === 'TEXT' ? (
          <input
            aria-label={label}
            placeholder={fallback}
            disabled={disabled}
            required={required}
            value={typeof value === 'string' ? value : ''}
            maxLength={p.maxLength ?? 256}
            onChange={(e) => change(e.target.value)}
          />
        ) : (
          <select
            aria-label={label}
            disabled={disabled}
            required={required}
            value={value === undefined ? '' : JSON.stringify(value)}
            onChange={(e) => change(choices.find((v) => JSON.stringify(v) === e.target.value))}
          >
            <option value="">{fallback}</option>
            {choices.map((v) => (
              <option key={String(v)} value={JSON.stringify(v)}>
                {typeof v === 'boolean' ? (v ? '是（true）' : '否（false）') : v}
              </option>
            ))}
          </select>
        )}
      </Field>
      <div className="field-note">
        {p.label && (
          <>
            <code>{p.key}</code> ·{' '}
          </>
        )}
        {p.help && <>{p.help} · </>}
        {value === undefined ? fallback : value === '' ? '将传入空字符串' : '已指定本次值'}
        {p.kind === 'TEXT' && <> · 最多 {p.maxLength ?? 256} 字</>}
      </div>
      {!disabled && value !== undefined && (
        <button type="button" className="button secondary small" onClick={() => change(undefined)}>
          重置参数
        </button>
      )}
      {!disabled && value === undefined && !p.required && p.kind === 'TEXT' && (
        <button type="button" className="button secondary small" onClick={() => change('')}>
          使用空字符串
        </button>
      )}
    </div>
  );
}

export function EntryParameterEditor({
  parameters: params = [],
  canEdit,
  variables,
  change,
}: {
  parameters?: EntryParameter[];
  canEdit: boolean;
  variables: string[];
  change: (next: EntryParameter[] | undefined) => void;
}) {
  const replace = (i: number, next: Partial<EntryParameter>) =>
    change(params.map((p, index) => (index === i ? { ...p, ...next } : p)));
  const add = (key = '') =>
    change([...params, { key, kind: 'TEXT', useVariable: key ? true : undefined }]);
  const available = variables.filter((key) => key && !params.some((p) => p.key === key));
  return (
    <details className="graph-field-card" data-graph-node-field="start.parameters">
      <summary>运行参数{params.length ? ' · ' + params.length : '（可选）'}</summary>
      <p className="field-note">
        仅向此入口开放普通变量，最多 12 项。参数值会出现在预览、审批和历史记录中，请勿填写凭据。
      </p>
      {params.map((p, i) => {
        const patch = (v: Partial<EntryParameter>) => replace(i, v);
        return (
          <fieldset disabled={!canEdit} className="graph-fields graph-entry-card" key={i}>
            <legend>参数 {i + 1}</legend>
            <div className="form-grid">
              <Field label="脚本变量名">
                <input
                  value={p.key}
                  maxLength={64}
                  placeholder="BUILD_MODE"
                  onChange={(e) => patch({ key: e.target.value })}
                />
              </Field>
              <Field label="显示名称">
                <input
                  maxLength={80}
                  value={p.label ?? ''}
                  onChange={(e) => patch({ label: e.target.value })}
                />
              </Field>
              <Field label="类型">
                <select
                  value={p.kind}
                  onChange={(e) =>
                    patch({
                      kind: e.target.value as EntryParameter['kind'],
                      defaultValue: undefined,
                      options: undefined,
                      maxLength: undefined,
                    })
                  }
                >
                  <option value="TEXT">短文本</option>
                  <option value="NUMBER">数值</option>
                  <option value="BOOLEAN">布尔值</option>
                  <option value="SELECT">单选</option>
                </select>
              </Field>
              {p.kind === 'TEXT' && (
                <Field label="字数上限">
                  <input
                    type="number"
                    min={1}
                    max={500}
                    value={p.maxLength ?? ''}
                    placeholder="256"
                    onChange={(e) =>
                      patch({ maxLength: e.target.value ? Number(e.target.value) : undefined })
                    }
                  />
                </Field>
              )}
              {p.kind === 'SELECT' && (
                <Field label="选项（每行一个，最多 20 项）">
                  <textarea
                    rows={3}
                    value={p.options?.join('\n') ?? ''}
                    onChange={(e) =>
                      patch({ options: e.target.value.split('\n'), defaultValue: undefined })
                    }
                  />
                </Field>
              )}
              <Field label="填写说明">
                <input
                  maxLength={240}
                  value={p.help ?? ''}
                  onChange={(e) => patch({ help: e.target.value })}
                />
              </Field>
            </div>
            <label className="checkbox-row">
              <input
                type="checkbox"
                checked={!!p.required}
                onChange={(e) => patch({ required: e.target.checked })}
              />
              必须提供有效值
            </label>
            <label className="checkbox-row">
              <input
                type="checkbox"
                checked={!!p.useVariable}
                onChange={(e) => patch({ useVariable: e.target.checked, defaultValue: undefined })}
              />
              复用同名普通变量，未填时沿用其值
            </label>
            {!p.useVariable && (
              <ParameterControl
                param={{
                  ...p,
                  label: '默认值',
                  help: undefined,
                  required: false,
                  defaultValue: undefined,
                  options: [...new Set(p.options?.filter(Boolean))],
                }}
                value={p.defaultValue}
                change={(v) => patch({ defaultValue: v })}
                disabled={!canEdit}
              />
            )}
            {canEdit && (
              <button
                type="button"
                className="button secondary small"
                onClick={() =>
                  change(params.length === 1 ? undefined : params.filter((_, index) => index !== i))
                }
              >
                移除参数
              </button>
            )}
          </fieldset>
        );
      })}
      {canEdit && params.length < 12 && (
        <div className="workbench-actions">
          {available.length > 0 && (
            <select aria-label="复用普通变量" value="" onChange={(e) => add(e.target.value)}>
              <option value="" disabled>
                复用普通变量
              </option>
              {available.map((key) => (
                <option key={key} value={key}>
                  {key}
                </option>
              ))}
            </select>
          )}
          <button type="button" className="button secondary small" onClick={() => add()}>
            添加运行参数
          </button>
        </div>
      )}
    </details>
  );
}
