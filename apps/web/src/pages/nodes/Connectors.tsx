import { useEffect, useRef, useState, type FormEvent, type ReactNode } from 'react';
import { Cable, Plus, Radio } from 'lucide-react';
import { api, post, message, useResource, formatTime } from '../../api';
import { Confirm, ErrorBanner, Field, Form, Loading, Section } from '../../components';
import { InlineEditor } from '../../InlineEditor';
import type { Credential } from '../../models';

export type Endpoint<T> = {
  id: string;
  name: string;
  revision: number;
  status: string;
  credentialId: string;
  credentialName: string;
  credentialStatus: string;
  config: T;
  deviceCount: number;
  connectPath?: string;
  health: {
    lastHeartbeat?: number;
    state: string;
    reason?: string;
    since: number;
    attempts: number;
    received: number;
    rejected: number;
  };
};
type Description<T> = {
  label: string;
  path: string;
  description: string;
  initial: T;
  test?: boolean;
  editor: (value: T, update: (v: T) => void) => ReactNode;
  detail: (entry: Endpoint<T>) => ReactNode;
};
const labels: Record<string, string> = {
  OFFLINE: '未连接',
  DISABLED: '已停用',
  ONLINE: '已连接',
  RECONNECTING: '等待重连',
  CONNECTING: '正在连接',
  NOT_LISTENING: '未配置专用 TLS 监听',
};

function EditConnector<T>({
  spec,
  entry,
  close,
  saved,
}: {
  spec: Description<T>;
  entry?: Endpoint<T>;
  close: () => void;
  saved: () => void;
}) {
  const [name, setName] = useState(entry?.name ?? '');
  const [credentialId, setKey] = useState(entry?.credentialId ?? '');
  const [config, update] = useState(entry?.config ?? spec.initial);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  const keys = useResource<Credential[]>('/credentials');
  async function save(e: FormEvent) {
    e.preventDefault();
    if (busy) return;
    setBusy(true);
    setError('');
    try {
      const body = { name, config, credentialId, expectedRevision: entry?.revision };
      if (entry)
        await api(spec.path + '/' + entry.id, { method: 'PATCH', body: JSON.stringify(body) });
      else await post(spec.path, body);
      saved();
    } catch (e) {
      setError(message(e));
    } finally {
      setBusy(false);
    }
  }
  return (
    <InlineEditor title={(entry ? '编辑' : '登记') + spec.label} onClose={close} busy={busy} wide>
      <Form
        onSubmit={save}
        onCancel={close}
        error={error}
        busy={busy}
        submit="保存接入"
        submitDisabled={!!keys.error}
      >
        <div className="node-field-grid">
          <Field label="接入名称" required>
            <input
              autoFocus
              required
              maxLength={100}
              value={name}
              onChange={(e) => setName(e.target.value)}
            />
          </Field>
          <Field label="接入凭据" required hint="在凭据中心保存独立的 API Key。">
            <select required value={credentialId} onChange={(e) => setKey(e.target.value)}>
              <option value="">选择凭据</option>
              {keys.data
                ?.filter(
                  (k) => k.type === 'API_KEY' && (k.status === 'ACTIVE' || k.id === credentialId),
                )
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
        <a href="#/credentials" className="text-link">
          前往凭据中心
        </a>
        {spec.editor(config, update)}
        {entry && (
          <p className="node-notice">
            保存将重建连接，影响 {entry.deviceCount}{' '}
            个关联节点。原确认需重新预览，已发操作请核实实际结果。
          </p>
        )}
      </Form>
    </InlineEditor>
  );
}

export function ConnectorList<T>({
  spec,
  endpointId,
}: {
  spec: Description<T>;
  endpointId?: string | null;
}) {
  const data = useResource<Endpoint<T>[]>(spec.path, 4000);
  const current = useRef<HTMLElement>(null);
  const loaded = data.data?.some((e) => e.id === endpointId);
  useEffect(() => {
    if (loaded) current.current?.scrollIntoView({ block: 'nearest' });
  }, [loaded, endpointId]);
  const [edit, setEdit] = useState<Endpoint<T> | 'new'>();
  const [check, setCheck] = useState<Endpoint<T>>();
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  const [notice, setNotice] = useState('');
  function start(entry: Endpoint<T> | 'new') {
    setEdit(entry);
    setNotice('');
    setError('');
  }
  async function run(e: Endpoint<T>, test: boolean) {
    setBusy(true);
    setError('');
    setNotice('');
    setCheck(undefined);
    try {
      const path = spec.path + '/' + e.id;
      if (test) {
        await post(path + '/test', { expectedRevision: e.revision });
        setNotice(e.name + ' · 连接成功，已验证凭据和主题订阅权限。');
      } else
        await api(path, {
          method: 'PATCH',
          body: JSON.stringify({
            expectedRevision: e.revision,
            status: e.status === 'ACTIVE' ? 'DISABLED' : 'ACTIVE',
          }),
        });
      await data.reload();
    } catch (e) {
      setError(message(e));
    } finally {
      setBusy(false);
    }
  }
  if (edit)
    return (
      <EditConnector
        spec={spec}
        entry={edit === 'new' ? undefined : edit}
        close={() => setEdit(undefined)}
        saved={() => {
          setEdit(undefined);
          void data.reload();
        }}
      />
    );
  return (
    <Section title={spec.label} subtitle={spec.description}>
      <div className="node-actions node-gateway-tools">
        <button className="button secondary" onClick={() => start('new')}>
          <Plus size={16} />
          登记{spec.label}
        </button>
      </div>
      <ErrorBanner error={error || data.error} retry={data.reload} />
      {notice && (
        <p className="node-notice" role="status">
          {notice}
        </p>
      )}
      {data.loading ? (
        <Loading />
      ) : (
        !data.data?.length &&
        !data.error && (
          <p className="node-notice">
            尚未登记接入。保存后可在节点详情里绑定各能力的用途和设备编号。
          </p>
        )
      )}
      {data.data?.map((e) => (
        <article
          key={e.id}
          className="node-gateway"
          aria-current={endpointId === e.id ? 'location' : undefined}
          aria-label={e.name}
          ref={e.id === endpointId ? current : undefined}
        >
          <div className="node-line">
            <div>
              <small>
                修订 {e.revision} · {e.deviceCount} 个节点
              </small>
              <strong>{e.name}</strong>
            </div>
            <div className="node-actions">
              {spec.test && (
                <button
                  className="button small secondary"
                  disabled={busy || e.status !== 'ACTIVE' || e.credentialStatus !== 'ACTIVE'}
                  onClick={() => void run(e, true)}
                >
                  <Cable size={15} />
                  测试连接
                </button>
              )}
              <button className="text-button" disabled={busy} onClick={() => start(e)}>
                编辑
              </button>
              <button
                className="text-button"
                disabled={busy}
                onClick={() => (e.status === 'ACTIVE' ? setCheck(e) : void run(e, false))}
              >
                {e.status === 'ACTIVE' ? '停用' : '启用'}
              </button>
            </div>
          </div>
          <div className="node-field-grid">
            <div>
              <small>连接状态</small>
              <div className="node-actions">
                <Radio size={16} />
                {labels[e.health.state] ?? e.health.state}
              </div>
              {e.health.reason && <p className="node-blocked">{e.health.reason}</p>}
              {!!e.health.since && <small>自 {formatTime(e.health.since)}</small>}
            </div>
            <div>
              <small>接入凭据</small>
              <a href="#/credentials" className="text-link">
                {e.credentialName}
                {e.credentialStatus !== 'ACTIVE' ? ' · 已停用' : ''}
              </a>
            </div>
            <div>
              <small>本次运行</small>连接 {e.health.attempts} 次 · 收到 {e.health.received} 条 ·
              拒绝 {e.health.rejected} 条
            </div>
            {spec.detail(e)}
          </div>
        </article>
      ))}
      {check && (
        <Confirm
          title={'停用 ' + check.name}
          description={
            '将中断连接，影响 ' + check.deviceCount + ' 个节点。已发操作可能需要人工核实。'
          }
          destructive
          onClose={() => setCheck(undefined)}
          onConfirm={() => void run(check, false)}
        />
      )}
    </Section>
  );
}

type Broker = {
  transport?: 'WSS' | 'TLS';
  path?: string;
  origin: string;
  address: string;
  username: string;
  prefix: string;
  topics: Record<string, string>;
};
const messages: Record<string, string> = {
  REPORT: '属性',
  COMMAND: '下发',
  RECEIPT: '回执',
  PROGRESS: '进度',
  EVENT: '事件',
  STATE: '状态',
  LOG: '日志',
};
const defaults = Object.fromEntries(Object.keys(messages).map((k) => [k, k.toLowerCase()]));
const mqtt: Description<Broker> = {
  label: 'MQTT 连接器',
  path: '/node-mqtt',
  test: true,
  description: '维序连接外部 Broker。密码由接入凭据提供，指令使用 QoS 1 且不保留。',
  initial: { origin: '', address: '', username: '', prefix: 'veyops/v1', topics: defaults },
  editor: (c, set) => (
    <>
      <div className="node-field-grid">
        <Field label="传输方式" required>
          <select
            value={c.transport ?? 'TLS'}
            onChange={(e) => {
              const useSocket = e.target.value === 'WSS';
              set({
                ...c,
                transport: useSocket ? 'WSS' : 'TLS',
                origin: c.origin.replace(/^(mqtts|wss):/, useSocket ? 'wss:' : 'mqtts:'),
                path: useSocket ? '/mqtt' : '',
              });
            }}
          >
            <option value="TLS">MQTT · TLS</option>
            <option value="WSS">MQTT over WSS</option>
          </select>
        </Field>
        {c.transport === 'WSS' && (
          <Field label="WebSocket 路径" required hint="与外部 Broker 的 mqtt 子协议路径一致。">
            <input
              required
              value={c.path ?? '/mqtt'}
              onChange={(e) => set({ ...c, path: e.target.value })}
            />
          </Field>
        )}
        <Field label="Broker 地址" required hint="证书需匹配主机名，必须使用 TLS。">
          <input
            required
            type="url"
            value={c.origin}
            placeholder={
              c.transport === 'WSS'
                ? 'wss://broker.example.com:443'
                : 'mqtts://broker.example.com:8883'
            }
            onChange={(e) => set({ ...c, origin: e.target.value })}
          />
        </Field>
        <Field label="固定 IP" required>
          <input
            required
            placeholder="10.20.0.10"
            value={c.address}
            onChange={(e) => set({ ...c, address: e.target.value })}
          />
        </Field>
        <Field label="Broker 用户名" required>
          <input
            required
            autoComplete="off"
            value={c.username}
            onChange={(e) => set({ ...c, username: e.target.value })}
          />
        </Field>
        <Field label="主题前缀" required hint="使用最多 4 段固定名称。">
          <input
            required
            value={c.prefix}
            onChange={(e) => set({ ...c, prefix: e.target.value })}
          />
        </Field>
      </div>
      <details className="node-evidence">
        <summary>自定义消息主题</summary>
        <div className="node-field-grid">
          {Object.entries(messages).map(([k, label]) => (
            <Field key={k} label={label + '主题'}>
              <input
                maxLength={48}
                value={c.topics[k]}
                onChange={(e) => set({ ...c, topics: { ...c.topics, [k]: e.target.value } })}
              />
            </Field>
          ))}
        </div>
      </details>
      <p className="node-notice">
        平台向 {c.prefix}/设备编号/{c.topics.COMMAND} 发布，订阅其余用途。请在 Broker
        为每台设备限制主题范围。
      </p>
    </>
  ),
  detail: ({ config: c }) => (
    <>
      <div>
        <small>{c.transport === 'WSS' ? 'MQTT over WSS' : 'MQTT · TLS'} · 固定 IP</small>
        {c.origin}
        {c.path} · {c.address}
      </div>
      <div>
        <small>订阅与下发</small>
        {c.prefix}/设备编号/消息名称
      </div>
      <div>
        <small>消息名称</small>
        {Object.entries(messages)
          .map(([k, label]) => label + ' ' + c.topics[k])
          .join(' · ')}
      </div>
    </>
  ),
};
type NativeConfig = { externalId: string; purposes: string[] };
const purposes: Record<string, string> = {
  REPORT: '上报',
  DISPATCH: '接收下发',
  RECEIPT: '进度与回执',
};
const native: Description<NativeConfig> = {
  label: 'WSS 客户端',
  path: '/node-wss',
  description: '客户端主动建立加密连接。新连接完成能力协商后替换旧连接，每台设备使用独立凭据。',
  initial: { externalId: '', purposes: ['REPORT'] },
  editor: (c, set) => (
    <>
      <Field label="设备编号" required hint="与客户端声明和节点接入线路保持一致。">
        <input
          required
          value={c.externalId}
          maxLength={96}
          onChange={(e) => set({ ...c, externalId: e.target.value })}
        />
      </Field>
      <fieldset className="node-field-box">
        <legend>允许用途</legend>
        <div className="node-actions">
          {Object.entries(purposes).map(([k, label]) => (
            <label className="check" key={k}>
              <input
                type="checkbox"
                checked={c.purposes.includes(k)}
                onChange={(e) =>
                  set({
                    ...c,
                    purposes: e.target.checked
                      ? [...c.purposes, k]
                      : c.purposes.filter((p) => p !== k),
                  })
                }
              />
              {label}
            </label>
          ))}
        </div>
      </fieldset>
      <p className="node-notice">
        设备只能在所选用途内声明已绑定的能力。选择至少 24 位的独立 API Key，通过 Authorization
        请求头传递。
      </p>
    </>
  ),
  detail: (e) => (
    <>
      <div>
        <small>设备编号 · 协议 v1</small>
        {e.config.externalId}
      </div>
      <div>
        <small>允许用途</small>
        {e.config.purposes.map((p) => purposes[p]).join(' · ')}
      </div>
      <div>
        <small>最近心跳</small>
        {e.health.lastHeartbeat ? formatTime(e.health.lastHeartbeat) : '暂无'}
      </div>
      <div>
        <small>专用 WSS 接入路径</small>
        <code>{e.connectPath}</code>
      </div>
    </>
  ),
};
export function ProtocolConnectors({
  enabled,
  protocol,
  endpointId,
}: {
  enabled: string[];
  protocol: string | null;
  endpointId: string | null;
}) {
  const mqttOn = enabled.includes('mqtt'),
    nativeOn = enabled.includes('wss');
  const [type, choose] = useState(mqttOn && !(nativeOn && protocol === 'wss') ? 'mqtt' : 'wss');
  return (
    <div className="node-stack">
      {mqttOn && nativeOn && (
        <div className="node-actions" role="group" aria-label="协议类型">
          <button
            className={'button small ' + (type === 'mqtt' ? 'primary' : 'secondary')}
            aria-pressed={type === 'mqtt'}
            onClick={() => choose('mqtt')}
          >
            MQTT
          </button>
          <button
            className={'button small ' + (type === 'wss' ? 'primary' : 'secondary')}
            aria-pressed={type === 'wss'}
            onClick={() => choose('wss')}
          >
            原生 WSS
          </button>
        </div>
      )}
      {type === 'mqtt' && mqttOn ? (
        <ConnectorList endpointId={endpointId} key={mqtt.path} spec={mqtt} />
      ) : nativeOn ? (
        <ConnectorList endpointId={endpointId} key={native.path} spec={native} />
      ) : null}
    </div>
  );
}
