import { useState, type FormEvent } from 'react';
import { api, ApiError, message } from '../../api';
import { Field, Form } from '../../components';
import { InlineEditor } from '../../InlineEditor';
import { PropertyEditor } from './Properties';
import { FieldBuilder, ValueFields, defaultsOf, sampleOf } from './NodeFields';
import {
  byVersion,
  refKey,
  roleLabels,
  transportLabels,
  type Capability,
  type Catalog,
  type Category,
  type Descriptor,
  type Template,
  type VersionRef,
} from './model';

export type Kind = 'type' | 'capability' | 'category';
export type Item = Category | Template | Capability;
export type Editor = {
  kind: Kind;
  item?: Item;
  mode: 'create' | 'draft' | 'next' | 'metadata' | 'preview';
};
export const titles = { type: '类型', capability: '能力', category: '分类' };
export const routes = {
  type: '/node-types',
  capability: '/node-capabilities',
  category: '/node-categories',
};
export function definitionPath(kind: Kind, item: Item) {
  return (
    routes[kind] + '/' + encodeURIComponent(item.id) + ('version' in item ? '/' + item.version : '')
  );
}
export function DefinitionPreview({ item, catalog }: { item: Item; catalog: Catalog }) {
  if (!('version' in item)) return <p>一级分类 · {item.id}</p>;
  const action = 'direction' in item;
  return (
    <div className="node-stack">
      {action ? (
        <div className="node-dim">
          {transportLabels[item.adapter]} · {roleLabels[item.permission]} ·{' '}
          {item.direction === 'REPORT'
            ? '只接收上报'
            : item.batch
              ? '支持整组执行'
              : '仅单节点控制'}
        </div>
      ) : (
        <>
          <div>
            默认能力 ·{' '}
            {item.defaults
              .map(
                (ref) =>
                  (byVersion(catalog.capabilities, ref)?.name ?? ref.id) + ' v' + ref.version,
              )
              .join('、') || '无'}
          </div>
          {item.summary.length > 0 && (
            <div>目录摘要 · {item.summary.map((f) => f.id + ' / ' + f.key).join('、')}</div>
          )}
        </>
      )}
      {item.builtin && item.id === 'server' && <p>服务器使用 SSH 凭据、指纹核对和登录测试。</p>}
      {item.fields.length > 0 && (
        <>
          <h3>
            {action ? (item.direction === 'ACTION' ? '动作参数' : '上报字段') : '接入表单预览'}
          </h3>
          <ValueFields fields={item.fields} values={defaultsOf(item.fields)} />
        </>
      )}
      {action && item.direction === 'REPORT' && (
        <>
          <h3>样例上报字段</h3>
          <pre className="node-code">{JSON.stringify(sampleOf(item.fields), null, 2)}</pre>
        </>
      )}
      {action && item.result.length > 0 && (
        <>
          <h3>回执字段</h3>
          <ValueFields fields={item.result} values={sampleOf(item.result)} />
        </>
      )}
    </div>
  );
}

function Defaults({
  catalog,
  selected,
  summary,
  change,
  setSummary,
}: {
  catalog: Catalog;
  selected: VersionRef[];
  summary: Template['summary'];
  change: (refs: VersionRef[]) => void;
  setSummary: (entries: Template['summary']) => void;
}) {
  const definitions = catalog.capabilities.filter(
    (c) => !c.builtin && (c.state === 'PUBLISHED' || byVersion(selected, c)),
  );
  const choices = selected.flatMap((ref) => {
    const cap = byVersion(definitions, ref);
    return cap?.direction === 'REPORT'
      ? cap.fields.map((f) => ({ id: ref.id, key: f.key, label: cap.name + ' · ' + f.label }))
      : [];
  });
  function select(ref: VersionRef, checked: boolean) {
    const remaining = selected.filter((v) => v.id !== ref.id);
    change(checked ? [...remaining, { id: ref.id, version: ref.version }] : remaining);
    setSummary(summary.filter((f) => f.id !== ref.id));
  }
  return (
    <section className="node-stack">
      <h3>默认能力</h3>
      {definitions.length === 0 && (
        <p className="node-dim">暂无可选能力。可以先保存草稿，发布能力后再添加。</p>
      )}
      <div className="node-choices">
        {definitions.map((c) => (
          <label key={refKey(c)} className="node-choice">
            <input
              type="checkbox"
              checked={!!byVersion(selected, c)}
              onChange={(e) => select(c, e.target.checked)}
            />
            <span>
              {c.name} v{c.version}
              <small>
                {transportLabels[c.adapter]} · {c.state === 'DISABLED' ? '已停用' : c.id}
              </small>
            </span>
          </label>
        ))}
      </div>
      {choices.length > 0 && (
        <>
          <h3>
            列表摘要 <small>最多六项</small>
          </h3>
          <div className="node-choices">
            {choices.map(({ id, key, label }) => {
              const match = (entry: { id: string; key: string }) =>
                entry.id === id && entry.key === key;
              const checked = summary.some(match);
              return (
                <label key={id + '/' + key} className="node-choice">
                  <input
                    type="checkbox"
                    checked={checked}
                    disabled={!checked && summary.length >= 6}
                    onChange={() =>
                      setSummary(
                        checked ? summary.filter((s) => !match(s)) : [...summary, { id, key }],
                      )
                    }
                  />
                  {label}
                </label>
              );
            })}
          </div>
        </>
      )}
    </section>
  );
}

export function DefinitionEditor({
  editor,
  catalog,
  onClose,
  onSaved,
}: {
  editor: Editor;
  catalog: Catalog;
  onClose: () => void;
  onSaved: () => void;
}) {
  const { item, kind, mode } = editor;
  const base = item && 'version' in item ? item : undefined;
  const template = base && 'defaults' in base ? base : undefined;
  const capability = base && 'direction' in base ? base : undefined;
  const versions = kind === 'type' ? catalog.types : catalog.capabilities;
  const version =
    mode === 'next'
      ? Math.max(0, ...versions.filter((v) => v.id === item?.id).map((v) => v.version)) + 1
      : (base?.version ?? 1);
  const [key, setKey] = useState(item?.id ?? '');
  const [name, setName] = useState(item?.name ?? '');
  const [categoryId, setCategory] = useState(
    template?.categoryId ??
      (catalog.categories.find((c) => c.id === 'iot') ?? catalog.categories[0])?.id ??
      '',
  );
  const [reportMode, setReportMode] = useState<'SNAPSHOT' | 'DELTA'>(
    capability?.policy?.reportMode ?? 'SNAPSHOT',
  );
  const [fields, setFields] = useState<Descriptor[]>(base?.fields ?? []);
  const [result, setResult] = useState<Descriptor[]>(capability?.result ?? []);
  const [direction, setDirection] = useState(capability?.direction ?? 'ACTION');
  const [permission, setPermission] = useState(
    capability?.permission === 'ADMIN' ? 'ADMIN' : 'OPERATOR',
  );
  const [automation, setAutomation] = useState(capability?.policy?.automation ?? false);
  const [approval, setApproval] = useState(capability?.policy?.approval ?? 'NONE');
  const [retry, setRetry] = useState(capability?.policy?.retry ?? 'NEVER');
  const [timeout, setTimeoutSeconds] = useState(capability?.policy?.timeoutSeconds ?? 300);
  const [batch, setBatch] = useState(capability?.batch ?? false);
  const [defaults, setDefaults] = useState<VersionRef[]>(template?.defaults ?? []);
  const [summary, setSummary] = useState<Template['summary']>(template?.summary ?? []);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  const [invalid, setInvalid] = useState('');
  const [publish, setPublish] = useState(false);
  const report = direction === 'REPORT';
  const metadata = mode === 'metadata' || kind === 'category';
  const create = mode === 'create' || mode === 'next';
  const noun = titles[kind];
  const title =
    (mode === 'create' ? '新建' : mode === 'next' ? '新增版本 · ' : '编辑') +
    noun +
    (metadata ? '' : ' v' + version);
  const fixedName = kind === 'type' && mode !== 'create' && !metadata;
  async function save(e: FormEvent<HTMLFormElement>) {
    e.preventDefault();
    if (busy) return;
    setBusy(true);
    setError('');
    setInvalid('');
    const path = create
      ? routes[kind]
      : metadata
        ? routes[kind] + '/' + item?.id
        : definitionPath(kind, base!);
    const config = metadata
      ? {}
      : kind === 'type'
        ? { defaults, summary }
        : {
            direction,
            adapter: 'INSTANCE',
            policy: report
              ? { reportMode }
              : { automation, approval, retry, timeoutSeconds: timeout, receipt: 'REQUIRED' },
            permission: report ? 'DEVICE' : permission,
            batch: !report && batch,
            result: report ? [] : result,
          };
    const payload = {
      name: name.trim(),
      ...(kind === 'type' ? { categoryId } : {}),
      ...(create
        ? { id: key.trim() }
        : { expectedRevision: metadata && template ? template.typeRevision : item?.revision }),
      ...(!metadata
        ? {
            state: publish ? 'PUBLISHED' : 'DRAFT',
            ...(create ? { version } : {}),
            fields,
            ...config,
          }
        : {}),
    };
    try {
      await api(path, { method: create ? 'POST' : 'PATCH', body: JSON.stringify(payload) });
      onSaved();
    } catch (e) {
      if (e instanceof ApiError && typeof e.details?.field === 'string')
        setInvalid(e.details.field);
      setError(
        message(e) +
          (e instanceof ApiError && e.status === 409 ? '。输入已保留，请重新核对最新版本。' : ''),
      );
    } finally {
      setBusy(false);
    }
  }
  return (
    <InlineEditor title={title} onClose={onClose} busy={busy} wide>
      <Form
        busy={busy}
        onSubmit={save}
        onCancel={onClose}
        submit={metadata ? '保存' : publish ? '发布' + noun : '保存草稿'}
        error={error}
      >
        <div className="node-field-grid">
          <Field label={noun + '名称'} required>
            <input
              required
              maxLength={kind === 'category' ? 80 : 100}
              autoFocus={!fixedName}
              readOnly={fixedName}
              value={name}
              onChange={(e) => setName(e.target.value)}
            />
          </Field>
          <Field label={noun + '标识'} required hint="以字母开头，保存后固定">
            <input
              required
              maxLength={64}
              pattern="[A-Za-z][A-Za-z0-9_.\-]{0,63}"
              readOnly={mode !== 'create'}
              value={key}
              placeholder={kind === 'capability' ? 'power.set' : 'plug'}
              onChange={(e) => setKey(e.target.value)}
            />
          </Field>
          {kind === 'type' && (
            <Field label="分类">
              <select
                required
                value={categoryId}
                disabled={fixedName}
                onChange={(e) => setCategory(e.target.value)}
              >
                {catalog.categories.map((c) => (
                  <option key={c.id} value={c.id}>
                    {c.name}
                  </option>
                ))}
              </select>
            </Field>
          )}
          {kind === 'capability' && (
            <>
              <Field label="能力方向">
                <select
                  value={direction}
                  onChange={(e) => {
                    setDirection(e.target.value as Capability['direction']);
                    if (e.target.value === 'ACTION')
                      setFields(
                        fields.map((f) => ({
                          ...f,
                          property: undefined,
                          intervalSeconds: undefined,
                          setBy: undefined,
                        })),
                      );
                  }}
                >
                  <option value="ACTION">控制动作</option>
                  <option value="REPORT">信息上报</option>
                </select>
              </Field>
              {!report && (
                <Field label="执行权限">
                  <select value={permission} onChange={(e) => setPermission(e.target.value)}>
                    <option value="OPERATOR">管理员与全局操作员</option>
                    <option value="ADMIN">仅管理员</option>
                  </select>
                </Field>
              )}
            </>
          )}
        </div>
        {kind === 'capability' && (
          <>
            {!report && (
              <label className="checkbox-row">
                <input
                  type="checkbox"
                  checked={batch}
                  onChange={(e) => setBatch(e.target.checked)}
                />
                允许同类型节点整组执行
              </label>
            )}
            {!report && (
              <>
                <label className="checkbox-row">
                  <input
                    type="checkbox"
                    checked={automation}
                    onChange={(e) => setAutomation(e.target.checked)}
                  />
                  允许经项目单独授权的自动执行
                </label>
                <div className="node-field-grid">
                  <Field label="业务回执时限上限（秒）">
                    <input
                      type="number"
                      min={1}
                      max={300}
                      required
                      value={timeout || ''}
                      onChange={(e) => setTimeoutSeconds(Number(e.target.value))}
                    />
                  </Field>
                  <Field label="审批要求">
                    <select value={approval} onChange={(e) => setApproval(e.target.value)}>
                      <option value="NONE">按项目授权</option>
                      <option value="INDEPENDENT">独立审批</option>
                    </select>
                  </Field>
                  <Field label="重试限制">
                    <select value={retry} onChange={(e) => setRetry(e.target.value)}>
                      <option value="NEVER">禁止重试</option>
                      <option value="MANUAL_FAILED">明确失败后手动重试</option>
                    </select>
                  </Field>
                </div>
              </>
            )}
            <p className="node-note">
              {report
                ? '至少定义一个上报字段。在节点上选择上报线路，静态参数保存在类型表单。'
                : '在节点上选择下发和回执线路。动作必须收到业务回执，自定义动作不支持 SSH。'}
            </p>
          </>
        )}
        {!metadata && (
          <>
            <FieldBuilder
              title={kind === 'type' ? '接入字段' : report ? '上报字段' : '动作参数'}
              fields={fields}
              property={kind === 'type'}
              change={setFields}
              invalid={invalid}
            />
            {kind === 'capability' && report && (
              <PropertyEditor
                fields={fields}
                setFields={setFields}
                catalog={catalog}
                mode={reportMode}
                change={setReportMode}
              />
            )}
            {kind === 'type' ? (
              <Defaults
                catalog={catalog}
                selected={defaults}
                change={setDefaults}
                summary={summary}
                setSummary={setSummary}
              />
            ) : (
              !report && (
                <FieldBuilder
                  title="回执字段"
                  fields={result}
                  change={setResult}
                  invalid={invalid}
                />
              )
            )}
            {fields.length > 0 && (
              <details className="node-preview">
                <summary>
                  预览{kind === 'type' ? '接入表单' : report ? '样例上报' : '动作表单'}
                </summary>
                {report && kind === 'capability' ? (
                  <pre className="node-code">{JSON.stringify(sampleOf(fields), null, 2)}</pre>
                ) : (
                  <ValueFields fields={fields} values={defaultsOf(fields)} />
                )}
              </details>
            )}
            <label className="checkbox-row">
              <input
                type="checkbox"
                checked={publish}
                onChange={(e) => setPublish(e.target.checked)}
              />
              立即发布，已接入节点保持原版本
            </label>
          </>
        )}
      </Form>
    </InlineEditor>
  );
}
