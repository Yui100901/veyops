import { RelatedResources } from '../../ResourceReferences';
import { useState, type FormEvent } from 'react';
import { Cable, Plus } from 'lucide-react';
import { api, post, message, useResource } from '../../api';
import { Confirm, ErrorBanner, Field, Form, Loading, Section } from '../../components';
import { InlineEditor } from '../../InlineEditor';
import type { Credential } from '../../models';
import { byVersion, refKey, type Catalog, type VersionRef } from './model';

type Operation = VersionRef & { operation: string; parameters: Record<string, string> };
export type Gateway = {
  id: string;
  name: string;
  origin: string;
  address: string;
  credentialId: string;
  credentialName: string;
  credentialStatus: string;
  status: string;
  deviceCount: number;
  operations: Operation[];
  revision: number;
};
export const activeGateway = (g: Gateway) =>
  g.status === 'ACTIVE' && g.credentialStatus === 'ACTIVE';

function GatewayEditor({
  gateway: g,
  catalog,
  close,
  saved,
}: {
  gateway?: Gateway;
  catalog: Catalog;
  close: () => void;
  saved: () => void;
}) {
  const keys = useResource<Credential[]>('/credentials');
  const [name, setName] = useState(g?.name ?? '');
  const [origin, setOrigin] = useState(g?.origin ?? '');
  const [address, setAddress] = useState(g?.address ?? '');
  const [key, setKey] = useState(g?.credentialId ?? '');
  const [ops, setOps] = useState<Operation[]>(g?.operations ?? []);
  const [error, setError] = useState('');
  const [busy, setBusy] = useState(false);
  const allowed = catalog.capabilities.filter(
    (c) => !c.builtin && c.direction === 'ACTION' && (c.state === 'PUBLISHED' || byVersion(ops, c)),
  );
  function update(op: Operation) {
    setOps(ops.map((o) => (refKey(o) === refKey(op) ? op : o)));
  }
  async function save(ev: FormEvent) {
    ev.preventDefault();
    if (busy) return;
    setBusy(true);
    setError('');
    try {
      const body = {
        name: name.trim(),
        origin: origin.trim(),
        address: address.trim(),
        credentialId: key,
        operations: ops,
        expectedRevision: g?.revision,
      };
      if (g) await api('/node-gateways/' + g.id, { method: 'PATCH', body: JSON.stringify(body) });
      else await post('/node-gateways', body);
      saved();
    } catch (e) {
      setError(message(e));
    } finally {
      setBusy(false);
    }
  }
  return (
    <InlineEditor title={g ? '编辑受管网关' : '登记受管网关'} onClose={close} busy={busy} wide>
      <Form
        onSubmit={save}
        onCancel={close}
        error={error}
        busy={busy}
        submitDisabled={!ops.length || !!keys.error}
        submit="保存网关"
      >
        <div className="node-field-grid">
          <Field label="网关名称" required>
            <input
              autoFocus
              required
              value={name}
              maxLength={100}
              onChange={(e) => setName(e.target.value)}
            />
          </Field>
          <Field
            label="HTTPS 源站"
            required
            hint="证书必须匹配主机名，只填写协议、域名与可选端口。"
          >
            <input
              required
              type="url"
              placeholder="https://gateway.example.com"
              value={origin}
              onChange={(e) => setOrigin(e.target.value)}
            />
          </Field>
          <Field label="固定 IP 地址" required hint="出站连接只访问此地址。">
            <input
              required
              value={address}
              placeholder="10.20.1.30"
              onChange={(e) => setAddress(e.target.value)}
            />
          </Field>
          <Field label="下发凭据" required>
            <select required value={key} onChange={(e) => setKey(e.target.value)}>
              <option value="">选择独立的 API Key</option>
              {keys.data
                ?.filter((k) => k.type === 'API_KEY' && (k.status === 'ACTIVE' || k.id === key))
                .map((k) => (
                  <option key={k.id} value={k.id}>
                    {k.name}
                    {k.status !== 'ACTIVE' ? ' · 已停用' : ''}
                  </option>
                ))}
            </select>
          </Field>
        </div>
        <ErrorBanner error={keys.error} retry={keys.reload} />
        <a className="text-link" href="#/credentials">
          前往凭据中心创建或轮换 API Key
        </a>
        <h3>允许的操作 · {ops.length}</h3>
        <p className="node-dim">
          选择已发布的能力，指定操作名和参数对应的网关字段。未勾选的操作无法下发。
        </p>
        {!allowed.length && (
          <a className="text-link" href="#/nodes?tab=catalog">
            先发布受管网关控制能力
          </a>
        )}
        {allowed.map((c) => {
          const op = byVersion(ops, c);
          return (
            <div className="node-field-box" key={refKey(c)}>
              <label className="node-actions">
                <input
                  type="checkbox"
                  checked={!!op}
                  onChange={() =>
                    setOps(
                      op
                        ? ops.filter((o) => o !== op)
                        : [
                            ...ops,
                            {
                              id: c.id,
                              version: c.version,
                              operation: c.id,
                              parameters: Object.fromEntries(c.fields.map((f) => [f.key, f.key])),
                            },
                          ],
                    )
                  }
                />
                {c.name} · {refKey(c)}
                {c.state !== 'PUBLISHED' ? ' · 已停用，请移除' : ''}
              </label>
              {op && (
                <div className="node-field-grid">
                  <Field label="操作名" required>
                    <input
                      required
                      maxLength={64}
                      value={op.operation}
                      onChange={(e) => update({ ...op, operation: e.target.value })}
                    />
                  </Field>
                  {c.fields.map((f) => (
                    <Field key={f.key} label={f.label + ' (' + f.key + ') → 网关字段'} required>
                      <input
                        required
                        maxLength={48}
                        value={op.parameters[f.key]}
                        onChange={(e) =>
                          update({
                            ...op,
                            parameters: { ...op.parameters, [f.key]: e.target.value },
                          })
                        }
                      />
                    </Field>
                  ))}
                </div>
              )}
            </div>
          );
        })}
        {!!g?.deviceCount && (
          <p className="node-note">
            网关已关联 {g.deviceCount}{' '}
            个节点。变更源站、固定地址、凭据引用或操作映射会吊销关联的回执令牌，请重新发放。
          </p>
        )}
      </Form>
    </InlineEditor>
  );
}

export function Gateways({ catalog, gatewayId }: { catalog: Catalog; gatewayId: string | null }) {
  const resource = useResource<Gateway[]>('/node-gateways');
  const [edit, setEdit] = useState<Gateway | 'create'>();
  const [check, setCheck] = useState<Gateway>();
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  const [notice, setNotice] = useState('');
  function close() {
    setEdit(undefined);
    setNotice('');
    setError('');
  }
  async function run(g: Gateway, test: boolean) {
    setBusy(true);
    setError('');
    setNotice('');
    setCheck(undefined);
    try {
      const path = '/node-gateways/' + g.id;
      if (test) {
        await post(path + '/test', { expectedRevision: g.revision });
        setNotice(g.name + ' · 连接正常，仅完成 HTTPS 健康检查。');
      } else {
        await api(path, {
          method: 'PATCH',
          body: JSON.stringify({
            status: g.status === 'ACTIVE' ? 'DISABLED' : 'ACTIVE',
            expectedRevision: g.revision,
          }),
        });
        await resource.reload();
      }
    } catch (e) {
      setError(message(e));
    } finally {
      setBusy(false);
    }
  }
  if (edit)
    return (
      <GatewayEditor
        gateway={edit === 'create' ? undefined : edit}
        catalog={catalog}
        close={close}
        saved={() => {
          close();
          void resource.reload();
        }}
      />
    );
  return (
    <div className="node-stack">
      <div className="node-line">
        <p className="node-dim">网关接收控制动作。仅上报的设备可直接在节点详情发放令牌。</p>
        <button className="button primary" onClick={() => setEdit('create')}>
          <Plus size={16} />
          登记网关
        </button>
      </div>
      <ErrorBanner error={error || resource.error} retry={resource.reload} />
      {notice && (
        <div className="node-note" role="status">
          {notice}
        </div>
      )}
      {check && (
        <Confirm
          title={'停用 ' + check.name}
          description={
            '将停止向该网关下发动作，并吊销 ' +
            check.deviceCount +
            ' 个关联节点的回执令牌。恢复后须重新发放。'
          }
          destructive
          onClose={() => setCheck(undefined)}
          onConfirm={() => void run(check, false)}
        />
      )}
      {resource.loading ? (
        <Loading />
      ) : (
        <Section title="受管 HTTPS 网关" subtitle="设备编号在同一网关内唯一。">
          {gatewayId && (
            <div className="node-note">
              {!resource.data?.some((g) => g.id === gatewayId) && '引用的网关不可用。'}
              <a className="text-link" href="#/nodes?tab=gateways">
                查看全部网关
              </a>
            </div>
          )}
          {!gatewayId && !resource.data?.length && !resource.error && (
            <p className="node-notice">
              尚未登记网关。请先在{' '}
              <a href="#/credentials" className="text-link">
                凭据中心
              </a>{' '}
              保存独立的 API Key。
            </p>
          )}
          {resource.data
            ?.filter((g) => !gatewayId || gatewayId === g.id)
            .map((g) => (
              <article className="node-gateway" key={g.id}>
                <div className="node-line">
                  <div className="node-actions">
                    <h3>{g.name}</h3>
                    <span className={'node-badge ' + (activeGateway(g) ? 'ACTIVE' : 'PAUSED')}>
                      {g.status !== 'ACTIVE'
                        ? '已停用'
                        : g.credentialStatus !== 'ACTIVE'
                          ? '凭据已停用'
                          : '启用中'}
                    </span>
                    <span>{g.deviceCount} 个节点</span>
                  </div>
                  <div className="node-actions">
                    <button
                      className="button small secondary"
                      disabled={busy || !activeGateway(g)}
                      onClick={() => void run(g, true)}
                    >
                      <Cable size={15} />
                      测试连接
                    </button>
                    <button className="text-button" disabled={busy} onClick={() => setEdit(g)}>
                      编辑
                    </button>
                    <button
                      className="text-button"
                      disabled={busy}
                      onClick={() => (g.status === 'ACTIVE' ? setCheck(g) : void run(g, false))}
                    >
                      {g.status === 'ACTIVE' ? '停用' : '启用'}
                    </button>
                  </div>
                </div>
                <div className="node-field-grid">
                  <div>
                    <small>HTTPS 源站 · 固定地址</small>
                    <p>
                      {g.origin} · {g.address}
                    </p>
                  </div>
                  <div>
                    <small>下发凭据</small>
                    <p>
                      <a className="text-link" href="#/credentials">
                        {g.credentialName}
                      </a>
                    </p>
                  </div>
                  <div>
                    <small>允许的操作</small>
                    {g.operations.map((o) => (
                      <p key={refKey(o)}>
                        {refKey(o)} → {o.operation}
                      </p>
                    ))}
                  </div>
                </div>
                <RelatedResources target={{ module: 'https', kind: 'GATEWAY', id: g.id }} />
              </article>
            ))}
        </Section>
      )}
    </div>
  );
}
