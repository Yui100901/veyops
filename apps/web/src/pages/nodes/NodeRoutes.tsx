import { useState } from 'react';
import { api, message, post, useResource } from '../../api';
import { ErrorBanner, Field, Loading } from '../../components';
import { byVersion, refKey, type Binding, type NodeDetail, type VersionRef } from './model';

const purposes = { REPORT: '上报', DISPATCH: '下发', RECEIPT: '回执' };
type Purpose = keyof typeof purposes;
type Spec = {
  purpose: Purpose;
  endpointId: string;
  externalId: string;
  fields?: Record<string, string>;
};
type Channel = Spec & { protocol: string; endpointRevision: number; revision: number };
type Item = VersionRef & { legacy: boolean; ready: boolean; routes: Channel[] };
type Channels = {
  revision: number;
  items: Item[];
  endpoints: {
    id: string;
    name: string;
    protocol: string;
    externalId?: string;
    purposes: Purpose[];
  }[];
};
type Preview = { stamp: string; revokedIdentities: number; blockedTargets: number };

function Edit({
  binding: b,
  path,
  item,
  channels,
  refresh,
  close,
}: {
  binding: Binding;
  path: string;
  item: Item;
  channels: Channels;
  refresh: () => void;
  close: () => void;
}) {
  const [routes, setRoutes] = useState<Spec[]>(() =>
    item.routes.map(({ purpose, endpointId, externalId, fields }) => ({
      purpose,
      endpointId: item.legacy ? '' : endpointId,
      externalId: item.legacy ? '' : externalId,
      fields: fields ?? {},
    })),
  );
  const [legacy, setLegacy] = useState(false);
  const [preview, setPreview] = useState<Preview>();
  const [error, setError] = useState('');
  const [busy, setBusy] = useState(false);
  async function submit() {
    if (busy) return;
    const input = {
      expectedRevision: channels.revision,
      id: b.id,
      version: b.version,
      legacy,
      routes: legacy ? [] : routes,
    };
    setBusy(true);
    setError('');
    try {
      if (!preview) setPreview(await post<Preview>(path + '/preview', input));
      else {
        await api(path, {
          method: 'PUT',
          body: JSON.stringify({ ...input, stamp: preview.stamp }),
        });
        refresh();
        close();
      }
    } catch (e) {
      setError(message(e));
      setPreview(undefined);
    } finally {
      setBusy(false);
    }
  }
  const update = (i: number, patch: Partial<Spec>) =>
    setRoutes((rows) => rows.map((s, j) => (j === i ? { ...s, ...patch } : s)));
  return (
    <form
      className="node-stack"
      onSubmit={(e) => {
        e.preventDefault();
        void submit();
      }}
    >
      <fieldset className="node-stack" disabled={busy || !!preview}>
        {!item.legacy && (
          <label className="checkbox-row">
            <input type="checkbox" checked={legacy} onChange={(e) => setLegacy(e.target.checked)} />
            恢复 HTTPS 接入，保存后需重新发放令牌
          </label>
        )}
        {!legacy &&
          routes.map((route, i) => {
            const fields = route.purpose === 'RECEIPT' ? b.result : b.fields;
            const name = purposes[route.purpose];
            return (
              <div className="node-stack" key={route.purpose}>
                <h4>{name}</h4>
                <div className="node-field-grid">
                  <Field label={name + '端点'}>
                    <select
                      required
                      value={route.endpointId}
                      onChange={(e) => {
                        const endpointId = e.target.value;
                        const endpoint = channels.endpoints.find((ep) => ep.id === endpointId);
                        update(i, {
                          endpointId,
                          externalId: endpoint?.externalId ?? route.externalId,
                        });
                      }}
                    >
                      <option value="">选择已登记端点</option>
                      {channels.endpoints
                        .filter((ep) => ep.purposes.includes(route.purpose))
                        .map((ep) => (
                          <option value={ep.id} key={ep.id}>
                            {ep.name} · {ep.protocol}
                          </option>
                        ))}
                    </select>
                  </Field>
                  <Field label={name + '设备编号'}>
                    <input
                      required
                      readOnly={
                        !!channels.endpoints.find((ep) => ep.id === route.endpointId)?.externalId
                      }
                      value={route.externalId}
                      maxLength={96}
                      onChange={(e) => update(i, { externalId: e.target.value })}
                    />
                  </Field>
                  {fields.map((f) => (
                    <Field key={f.key} label={f.label + ' → 外部字段'}>
                      <input
                        maxLength={48}
                        required
                        pattern="[A-Za-z][A-Za-z0-9_]{0,47}"
                        value={route.fields?.[f.key] ?? f.key}
                        onChange={(e) =>
                          update(i, { fields: { ...route.fields, [f.key]: e.target.value } })
                        }
                      />
                    </Field>
                  ))}
                </div>
              </div>
            );
          })}
      </fieldset>
      {preview && (
        <p className="node-notice" role="status">
          将吊销 {preview.revokedIdentities} 个 HTTPS 令牌，阻止 {preview.blockedTargets}{' '}
          个待发送目标。旧预览将失效。
        </p>
      )}
      <ErrorBanner error={error} />
      <div className="node-actions">
        <button className="button primary" disabled={busy}>
          {preview ? '确认切换线路' : '预览线路变更'}
        </button>
        <button
          type="button"
          className="text-button"
          disabled={busy}
          onClick={preview ? () => setPreview(undefined) : close}
        >
          {preview ? '返回修改' : '取消'}
        </button>
      </div>
    </form>
  );
}
function ChannelList({ node, refresh }: { node: NodeDetail; refresh: () => void }) {
  const path = '/nodes/' + encodeURIComponent(node.id) + '/routes';
  const { data, error, loading, reload } = useResource<Channels>(path);
  const [editing, setEditing] = useState('');
  if (loading) return <Loading />;
  if (!data || error || data.revision !== node.revision)
    return (
      <ErrorBanner
        error={error || '配置已更改，请刷新节点详情。'}
        retry={() => {
          refresh();
          void reload();
        }}
      />
    );
  return (
    <div className="node-stack">
      {data.items.map((item) => {
        const b = byVersion(node.bindings, item);
        if (!b) return null;
        return (
          <div key={refKey(b)} className="node-stack">
            <div className="node-line">
              <strong>
                {b.name} v{b.version}
              </strong>
              <span className={'node-badge ' + (item.ready ? 'ACTIVE' : 'PAUSED')}>
                {item.ready ? '已就绪' : '未就绪'}
              </span>
            </div>
            {item.routes.map((r) => (
              <div key={r.purpose} className="node-dim">
                {purposes[r.purpose]} · {r.protocol} · {r.externalId || '尚未绑定'}
                {r.endpointRevision > 0 ? ' · 端点修订 ' + r.endpointRevision : ''}
              </div>
            ))}
            {b.builtin ? (
              <p>使用服务器的 SSH 指纹和凭据，不能更换协议。</p>
            ) : editing === b.id ? (
              <Edit
                binding={b}
                path={path}
                item={item}
                channels={data}
                refresh={refresh}
                close={() => setEditing('')}
              />
            ) : data.endpoints.length || !item.legacy ? (
              <button
                type="button"
                className="button secondary small"
                disabled={!b.enabled || b.state !== 'PUBLISHED'}
                onClick={() => setEditing(b.id)}
              >
                编辑线路 · {b.name}
              </button>
            ) : (
              <span>使用下方的 HTTPS 接入配置。登记其他端点后可切换。</span>
            )}
          </div>
        );
      })}
    </div>
  );
}
export function NodeRoutes(props: { node: NodeDetail; refresh: () => void }) {
  const [open, setOpen] = useState(false);
  return (
    <details className="node-note" onToggle={(e) => setOpen(e.currentTarget.open)}>
      <summary>接入线路</summary>
      {open && <ChannelList {...props} />}
    </details>
  );
}
