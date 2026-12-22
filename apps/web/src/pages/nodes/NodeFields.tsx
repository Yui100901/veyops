import { Field } from '../../components';
import type { Descriptor, FieldType, Value, Values } from './model';
import type { Credential } from '../../models';
import { parseTags } from './model';
import { Plus, Trash2 } from 'lucide-react';

const typeNames: Record<FieldType, string> = {
  text: '文本',
  number: '数值',
  integer: '整数',
  boolean: '开关',
  enum: '枚举',
  credential: '凭据引用',
};

export function defaultsOf(fields: Descriptor[]) {
  const values: Values = {};
  for (const f of fields) if (f.default !== undefined) values[f.key] = f.default;
  return values;
}
export function sampleOf(fields: Descriptor[]) {
  const values: Values = {};
  for (const f of fields)
    values[f.key] =
      f.default ??
      (f.type === 'boolean'
        ? true
        : f.type === 'text'
          ? '示例'
          : f.type === 'enum'
            ? (f.options?.[0] ?? '')
            : (f.min ?? Math.min(f.max ?? 1, 1)));
  return values;
}
function numeric(type: FieldType) {
  return type === 'integer' || type === 'number';
}
function ValueInput({
  field: f,
  value,
  onChange,
  credentials,
  label,
  disabled,
  invalid,
}: {
  field: Descriptor;
  value?: Value;
  onChange: (value?: Value) => void;
  credentials?: Credential[];
  label: string;
  disabled?: boolean;
  invalid?: boolean;
}) {
  const props = {
    'aria-label': label,
    'aria-invalid': invalid,
    required: f.required,
    disabled,
    value: value === undefined ? '' : String(value),
  };
  if (f.type === 'enum' || f.type === 'boolean' || f.type === 'credential') {
    const choices =
      f.type === 'credential'
        ? (credentials ?? [])
            .filter(
              (c) =>
                c.status === 'ACTIVE' &&
                ['API_KEY', 'API_SECRET', 'CUSTOM_SECRET', 'USERNAME_PASSWORD'].includes(c.type),
            )
            .map((c) => [c.id, c.name + ' · ' + c.type])
        : f.type === 'boolean'
          ? [
              ['true', '开启'],
              ['false', '关闭'],
            ]
          : (f.options ?? []).map((v) => [v, v]);
    return (
      <select
        {...props}
        onChange={(e) => {
          const v = e.target.value;
          onChange(!v ? undefined : f.type === 'boolean' ? v === 'true' : v);
        }}
      >
        <option value="">请选择</option>
        {choices.map(([v, name], i) => (
          <option key={i} value={v}>
            {name}
          </option>
        ))}
      </select>
    );
  }
  if (numeric(f.type))
    return (
      <input
        {...props}
        type="number"
        min={f.min}
        max={f.max}
        step={f.type === 'integer' ? 1 : 'any'}
        onChange={(e) => onChange(e.target.value === '' ? undefined : e.target.valueAsNumber)}
      />
    );
  return (
    <input
      {...props}
      type="text"
      maxLength={65536}
      onChange={(e) => onChange(e.target.value || undefined)}
    />
  );
}
export function describeField(f: Descriptor) {
  return [
    typeNames[f.type],
    numeric(f.type) && (f.min !== undefined || f.max !== undefined)
      ? (f.min ?? '不限') + ' 至 ' + (f.max ?? '不限')
      : '',
    f.unit,
    f.type === 'enum' ? f.options?.join(' / ') : '',
  ]
    .filter(Boolean)
    .join(' · ');
}
export function ValueFields({
  fields,
  values = {},
  change,
  credentials,
  invalid,
}: {
  fields: Descriptor[];
  values?: Values;
  change?: (values: Values) => void;
  credentials?: Credential[];
  invalid?: string;
}) {
  return (
    <div className="node-field-grid">
      {fields.map((f, i) => (
        <Field
          key={i}
          label={f.label || f.key || '待命名字段'}
          required={f.required}
          hint={invalid === f.key ? '请核对该字段 · ' + describeField(f) : describeField(f)}
        >
          <ValueInput
            field={f}
            label={f.label || f.key || '待命名字段'}
            disabled={!change}
            credentials={credentials}
            invalid={invalid === f.key}
            value={values[f.key]}
            onChange={(v) => {
              const next = { ...values };
              if (v === undefined) delete next[f.key];
              else next[f.key] = v;
              change?.(next);
            }}
          />
        </Field>
      ))}
    </div>
  );
}

export function FieldBuilder({
  title,
  fields,
  change,
  property,
  invalid,
}: {
  title: string;
  fields: Descriptor[];
  change: (fields: Descriptor[]) => void;
  property?: boolean;
  invalid?: string;
}) {
  function update(i: number, field: Descriptor) {
    change(fields.map((v, j) => (i === j ? field : v)));
  }
  return (
    <section className="node-field-builder">
      <div className="node-line">
        <h3>{title}</h3>
        <button
          className="button secondary small"
          type="button"
          disabled={fields.length >= 64}
          onClick={() => change([...fields, { key: '', label: '', type: 'text' }])}
        >
          <Plus size={15} />
          添加{title}
        </button>
      </div>
      {fields.map((f, i) => {
        const patch = (v: Partial<Descriptor>) => update(i, { ...f, ...v });
        return (
          <fieldset key={i} className="node-field-box">
            <legend>
              {title} {i + 1}
            </legend>
            <div className="node-field-grid">
              <Field label="字段标识" required>
                <input
                  value={f.key}
                  aria-invalid={invalid === f.key}
                  required
                  maxLength={48}
                  pattern="[A-Za-z][A-Za-z0-9_]{0,47}"
                  title="字母开头，可用字母、数字与下划线"
                  placeholder="temperature"
                  onChange={(e) => patch({ key: e.target.value })}
                />
              </Field>
              <Field label="显示名称" required>
                <input
                  value={f.label}
                  required
                  maxLength={80}
                  placeholder="温度"
                  onChange={(e) => patch({ label: e.target.value })}
                />
              </Field>
              <Field label="字段类型">
                <select
                  value={f.type}
                  onChange={(e) =>
                    update(i, {
                      key: f.key,
                      label: f.label,
                      type: e.target.value as FieldType,
                      required: f.required,
                    })
                  }
                >
                  {Object.entries(typeNames)
                    .filter(([key]) => property || key !== 'credential')
                    .map(([key, label]) => (
                      <option key={key} value={key}>
                        {label}
                      </option>
                    ))}
                </select>
              </Field>
              {numeric(f.type) && (
                <>
                  <Field label="最小值">
                    <input
                      type="number"
                      step={f.type === 'integer' ? 1 : 'any'}
                      value={f.min ?? ''}
                      max={f.max}
                      onChange={(e) =>
                        patch({ min: e.target.value === '' ? undefined : e.target.valueAsNumber })
                      }
                    />
                  </Field>
                  <Field label="最大值">
                    <input
                      type="number"
                      step={f.type === 'integer' ? 1 : 'any'}
                      value={f.max ?? ''}
                      min={f.min}
                      onChange={(e) =>
                        patch({ max: e.target.value === '' ? undefined : e.target.valueAsNumber })
                      }
                    />
                  </Field>
                  <Field label="单位">
                    <input
                      maxLength={24}
                      value={f.unit ?? ''}
                      placeholder="°C"
                      onChange={(e) => patch({ unit: e.target.value })}
                    />
                  </Field>
                </>
              )}
              {f.type === 'enum' && (
                <Field label="枚举选项" hint="多个选项用逗号分隔">
                  <input
                    required
                    value={(f.options ?? []).join(',')}
                    onChange={(e) => patch({ options: e.target.value.split(/[,，]/) })}
                    onBlur={() => patch({ options: parseTags((f.options ?? []).join(',')) })}
                  />
                </Field>
              )}
              {f.type !== 'credential' && (
                <Field label="默认值">
                  <ValueInput
                    field={{ ...f, required: false }}
                    value={f.default}
                    label="默认值"
                    onChange={(v) => patch({ default: v })}
                  />
                </Field>
              )}
            </div>
            <div className="node-line">
              <label className="checkbox-row">
                <input
                  type="checkbox"
                  checked={!!f.required}
                  onChange={(e) => patch({ required: e.target.checked })}
                />
                必填
              </label>
              <button
                type="button"
                className="text-button"
                onClick={() => change(fields.filter((_, j) => i !== j))}
              >
                <Trash2 size={14} />
                移除字段
              </button>
            </div>
          </fieldset>
        );
      })}
    </section>
  );
}
