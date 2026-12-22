import { useState } from 'react';
import { message, post, useResource } from '../../api';
import { Confirm, ErrorBanner, Field, Loading, Modal } from '../../components';
import { activeGateway, type Gateway } from './Gateways';
import { byVersion, refKey, type Binding, type NodeDetail, type VersionRef } from './model';

type Identity = VersionRef & { purpose: 'REPORT' | 'RECEIPT'; status: string; revision: number };
type Access = {
  revision: number;
  device?: { gatewayId: string; externalId: string };
  identities: Identity[];
};
type Props = { node: NodeDetail; refresh: () => void };

export function NodeAccess({ node, refresh }: Props) {
  const path = '/nodes/' + node.id;
  const current = useResource<Access>(path + '/access');
  const gateways = useResource<Gateway[]>(
    node.bindings.some((b) => b.protocol === 'GATEWAY') ? '/node-gateways' : null,
  );
  const [error, setError] = useState('');
  const [busy, setBusy] = useState(false);
  const [token, setToken] = useState('');
  const [change, setChange] = useState<{
    title: string;
    info: string;
    route: string;
    payload: object;
  }>();
  const [gateway, setGateway] = useState<string>();
  const [external, setExternal] = useState<string>();
  const view = current.data;
  const bound = view?.device;
  const selected = gateway ?? bound?.gatewayId ?? '';
  const ext = external ?? bound?.externalId ?? '';
  const changed = selected !== bound?.gatewayId || ext !== bound?.externalId;
  const stale = node.revision !== view?.revision;
  const blocked = stale || busy;
  async function apply() {
    if (!change || !view || blocked) return;
    setBusy(true);
    setError('');
    setChange(undefined);
    try {
      const { token, ...data } = await post<Access & { token?: string }>(
        path + '/' + change.route,
        { ...change.payload, expectedRevision: view.revision },
      );
      current.setData(data);
      setToken(token ?? '');
      setExternal(undefined);
      setGateway(undefined);
      refresh();
    } catch (e) {
      setError(message(e));
    } finally {
      setBusy(false);
    }
  }
  function request(b: Binding, action: 'ISSUE' | 'ROTATE' | 'DISABLE') {
    const report = b.direction === 'REPORT';
    setChange({
      title:
        { ISSUE: '发放', ROTATE: '轮换', DISABLE: '停用' }[action] +
        (report ? '上报' : '回执') +
        '令牌',
      info:
        node.name +
        ' · ' +
        refKey(b) +
        '。' +
        (action === 'ISSUE'
          ? '新令牌仅展示一次。'
          : action === 'ROTATE'
            ? '旧令牌立即失效。新令牌仅展示一次，请同步更新设备。'
            : '令牌立即失效，恢复需要重新发放。'),
      route: 'identities',
      payload: { id: b.id, version: b.version, action, purpose: report ? 'REPORT' : 'RECEIPT' },
    });
  }
  if (current.loading || gateways.loading) return <Loading />;
  const retry = () => {
    void current.reload();
    void gateways.reload();
    refresh();
  };
  return (
    <section className="node-stack">
      <div className="node-line">
        <h3>设备接入与身份</h3>
        <a href="#/nodes?tab=gateways" className="text-link">
          管理受管网关
        </a>
      </div>
      <ErrorBanner
        error={
          error ||
          current.error ||
          gateways.error ||
          (stale ? '接入配置已变化，请刷新后核对。' : '')
        }
        retry={retry}
      />
      {change && (
        <Confirm
          title={change.title}
          description={change.info}
          onClose={() => setChange(undefined)}
          onConfirm={() => void apply()}
          destructive={
            change.payload && 'action' in change.payload
              ? change.payload.action !== 'ISSUE'
              : !!bound
          }
        />
      )}
      {token && (
        <Modal
          title="请保存设备令牌"
          description="仅本次展示。请通过安全渠道配置到对应设备或网关，关闭后无法再次查看。"
          onClose={() => setToken('')}
        >
          <div className="form-body">
            <code className="node-one-time">{token}</code>
            <button className="button primary" onClick={() => setToken('')}>
              已保存，关闭
            </button>
          </div>
        </Modal>
      )}
      {view && (bound || node.bindings.some((b) => b.protocol === 'GATEWAY')) && (
        <div className="node-field-box">
          <div className="node-field-grid">
            <Field label="控制网关">
              <select value={selected} onChange={(e) => setGateway(e.target.value)}>
                <option value="">选择网关</option>
                {gateways.data?.map((g) => (
                  <option key={g.id} value={g.id} disabled={!activeGateway(g)}>
                    {g.name}
                    {activeGateway(g) ? '' : ' · 不可用'}
                  </option>
                ))}
              </select>
            </Field>
            <Field label="外部设备编号">
              <input maxLength={96} value={ext} onChange={(e) => setExternal(e.target.value)} />
            </Field>
          </div>
          <div className="node-actions">
            <button
              className="button secondary small"
              disabled={blocked || !changed || !selected || !ext.trim()}
              onClick={() =>
                setChange({
                  title: bound ? '重新绑定网关' : '绑定网关',
                  info:
                    node.name +
                    ' → ' +
                    gateways.data?.find((g) => g.id === selected)?.name +
                    ' / ' +
                    ext +
                    (bound ? '。现有回执令牌将失效。' : ''),
                  route: 'gateway',
                  payload: { gatewayId: selected, externalId: ext.trim() },
                })
              }
            >
              {bound ? '重新绑定' : '绑定网关'}
            </button>
            {bound && (
              <button
                className="text-button"
                disabled={blocked}
                onClick={() =>
                  setChange({
                    title: '解除网关绑定',
                    info: '将吊销此节点的回执令牌，无法继续下发。',
                    route: 'gateway',
                    payload: { detach: true },
                  })
                }
              >
                解除绑定
              </button>
            )}
          </div>
        </div>
      )}
      {view &&
        node.bindings
          .filter((b) => b.protocol === 'GATEWAY' || b.protocol === 'HTTPS')
          .map((b) => {
            const identity = byVersion(view.identities, b);
            const valid = identity?.status === 'ACTIVE';
            const report = b.direction === 'REPORT';
            const label = report ? '上报' : '回执';
            const g = gateways.data?.find((v) => v.id === bound?.gatewayId);
            const missing = !report && (!g || !activeGateway(g) || !byVersion(g.operations, b));
            const disabled =
              blocked ||
              node.state !== 'ACTIVE' ||
              !b.enabled ||
              b.state !== 'PUBLISHED' ||
              missing;
            return (
              <div className="node-binding node-line" key={refKey(b)}>
                <div>
                  <strong>
                    {b.name} · {label}身份
                  </strong>
                  <p className="node-dim">
                    {valid ? '已发放 · 修订 ' + identity.revision : identity ? '已停用' : '未发放'}{' '}
                    · {report ? '直接 HTTPS 上报' : missing ? '需绑定允许该动作的网关' : refKey(b)}
                  </p>
                </div>
                <div className="node-actions">
                  <button
                    className="button small secondary"
                    disabled={disabled}
                    onClick={() => request(b, valid ? 'ROTATE' : 'ISSUE')}
                  >
                    {valid ? '轮换' : '发放'}
                    {label}令牌
                  </button>
                  {valid && (
                    <button
                      className="text-button"
                      disabled={blocked}
                      onClick={() => request(b, 'DISABLE')}
                    >
                      停用{label}令牌
                    </button>
                  )}
                </div>
              </div>
            );
          })}
    </section>
  );
}
