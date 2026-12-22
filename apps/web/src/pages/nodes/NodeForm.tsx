import { useState, type FormEvent } from 'react';
import { ArrowRight } from 'lucide-react';
import { ApiError, api, message, post, useResource } from '../../api';
import { ErrorBanner, Field, Form } from '../../components';
import { InlineEditor } from '../../InlineEditor';
import type { Credential } from '../../models';
import { useNodeImpact, type NodeImpact } from './NodeImpact';
import { defaultsOf, ValueFields } from './NodeFields';
import {
  byVersion,
  parseTags,
  refKey,
  type Catalog,
  type NodeDetail,
  type Template,
  type Values,
} from './model';

export type Upgrade = {
  upgradeHash: string;
  fromVersion: number;
  toVersion: number;
  defaultsBefore: { id: string; version: number }[];
  defaultsAfter: { id: string; version: number }[];
};
type FormActions = { catalog: Catalog; onClose: () => void; onSaved: (node: NodeDetail) => void };
export function NewNode({ catalog, onClose, onSaved }: FormActions) {
  const choices = catalog.types.filter((t) => t.state === 'PUBLISHED');
  const [choice, setChoice] = useState('');
  const template = choices.find((t) => refKey(t) === choice);
  return (
    <InlineEditor title="接入节点" onClose={onClose} wide>
      <div className="form-body">
        <Field label="节点类型" required hint="选择已发布的类型及版本。默认能力会复制到新节点。">
          <select
            aria-label="节点类型"
            value={choice}
            onChange={(e) => setChoice(e.target.value)}
            autoFocus
          >
            <option value="">选择节点类型</option>
            {catalog.categories.map((c) => (
              <optgroup key={c.id} label={c.name}>
                {choices
                  .filter((t) => t.categoryId === c.id)
                  .map((t) => (
                    <option key={refKey(t)} value={refKey(t)}>
                      {t.name} v{t.version}
                    </option>
                  ))}
              </optgroup>
            ))}
          </select>
        </Field>
        {!template && (
          <a className="text-link" href="#/nodes?tab=catalog">
            管理类型与能力
          </a>
        )}
      </div>
      {template?.id === 'server' ? (
        <div className="form-body">
          <p className="node-note">继续填写主机地址，选择 SSH 凭据，探测指纹并验证登录。</p>
          <div>
            <a className="button primary" href="#/servers?new=server">
              继续接入服务器 <ArrowRight size={16} />
            </a>
          </div>
        </div>
      ) : (
        template && (
          <NodeForm
            key={choice}
            template={template}
            catalog={catalog}
            onSaved={onSaved}
            onClose={onClose}
          />
        )
      )}
    </InlineEditor>
  );
}
export function NodeForm({
  node,
  template,
  upgrade,
  catalog,
  onClose,
  onSaved,
}: FormActions & { node?: NodeDetail; template: Template; upgrade?: Upgrade }) {
  const [name, setName] = useState(node?.name ?? '');
  const [tags, setTags] = useState(node?.tags.join('，') ?? '');
  const [description, setDescription] = useState(node?.description ?? '');
  const [values, setValues] = useState<Values>(() => {
    const fields = defaultsOf(template.fields);
    for (const f of template.fields)
      if (node && Object.hasOwn(node.properties, f.key)) fields[f.key] = node.properties[f.key];
    return fields;
  });
  const [error, setError] = useState('');
  const [field, setField] = useState('');
  const [busy, setBusy] = useState(false);
  const [newer, setNewer] = useState<NodeDetail>();
  const [revision, setRevision] = useState(node?.revision);
  const impact = useNodeImpact();
  const needsCredentials = template.fields.some((f) => f.type === 'credential');
  const credentials = useResource<Credential[]>(needsCredentials ? '/credentials' : null);
  const path = '/nodes/' + node?.id;
  const disabled = (upgrade || !node) && template.state !== 'PUBLISHED';
  async function save(e: FormEvent) {
    e.preventDefault();
    if (busy || disabled || newer) return;
    setBusy(true);
    setError('');
    setField('');
    const body = {
      name: name.trim(),
      tags: parseTags(tags),
      description,
      properties: values,
      typeId: template.id,
      typeVersion: template.version,
      upgradeHash: upgrade?.upgradeHash,
      expectedRevision: revision,
    };
    try {
      if (!node) {
        onSaved(await post<NodeDetail>('/nodes', body));
        return;
      }
      const review = upgrade ? await post<NodeImpact>(path + '/impact', body) : undefined;
      const updated = await impact.submit<NodeDetail>(
        path,
        { method: 'PATCH', body: JSON.stringify(body) },
        review?.changed && (review.confirmationRequired || review.groups.length > 0)
          ? review
          : undefined,
      );
      if (updated) onSaved(updated);
    } catch (err) {
      setError(message(err));
      if (err instanceof ApiError) {
        if (typeof err.details?.field === 'string') setField(err.details.field);
        if (err.status === 409 && node) {
          const fresh = await api<NodeDetail>(path).catch(() => undefined);
          if (fresh && fresh.revision !== revision) setNewer(fresh);
        }
      }
    } finally {
      setBusy(false);
    }
  }
  return (
    <>
      {impact.dialog}
      <Form
        onSubmit={save}
        onCancel={onClose}
        busy={busy}
        submitDisabled={!!disabled || !!newer}
        error={error}
        submit={upgrade ? '确认升级到 v' + template.version : node ? '保存修改' : '保存节点'}
      >
        <div className="node-field-grid">
          <Field label="节点名称" required>
            <input
              name="name"
              aria-label="节点名称"
              autoFocus
              required
              value={name}
              maxLength={100}
              onChange={(e) => setName(e.target.value)}
            />
          </Field>
          <Field label="标签">
            <input
              aria-label="标签"
              placeholder="多个标签用逗号分隔"
              value={tags}
              onChange={(e) => setTags(e.target.value)}
            />
          </Field>
        </div>
        <Field label="说明">
          <textarea
            rows={2}
            value={description}
            maxLength={2000}
            onChange={(e) => setDescription(e.target.value)}
          />
        </Field>
        {template.fields.length > 0 && (
          <>
            <h3>{template.name} · 接入属性</h3>
            <ValueFields
              fields={template.fields}
              values={values}
              change={setValues}
              invalid={field}
              credentials={credentials.data}
            />
          </>
        )}
        {needsCredentials && (
          <>
            <ErrorBanner error={credentials.error} retry={credentials.reload} />
            <p>
              请在
              <a className="text-link" href="#/credentials" target="_blank" rel="noreferrer">
                凭据中心
              </a>
              登记密钥后{' '}
              <button type="button" className="text-button" onClick={credentials.reload}>
                刷新凭据
              </button>
            </p>
          </>
        )}
        {!node && (
          <div className="node-note">
            默认能力 ·{' '}
            {template.defaults
              .map((r) => (byVersion(catalog.capabilities, r)?.name ?? r.id) + ' v' + r.version)
              .join('、') || '未配置'}
            。接入后可为单个节点调整能力。
          </div>
        )}
        {disabled && <p role="alert">类型已停用，请选择已发布的版本。</p>}
        {newer && (
          <div role="alert" className="node-note">
            <strong>节点已更新，表单内容已保留</strong>
            <p>
              最新修订 {newer.revision} · {newer.name} · {newer.tags.join('、')} ·{' '}
              {newer.description}
            </p>
            {template.fields
              .filter((f) => f.type !== 'credential')
              .map((f) => (
                <p key={f.key}>
                  {f.label} · {String(newer.properties[f.key] ?? '未填写')}
                </p>
              ))}
            {!upgrade && newer.typeVersion === template.version && newer.state !== 'REMOVED' && (
              <button
                className="button secondary"
                type="button"
                onClick={() => {
                  setRevision(newer.revision);
                  setNewer(undefined);
                  setError('请核对保留的内容，再次提交将更新最新修订。');
                }}
              >
                核对后保留输入
              </button>
            )}
            <button className="text-button" type="button" onClick={() => onSaved(newer)}>
              加载最新版本
            </button>
          </div>
        )}
      </Form>
    </>
  );
}
