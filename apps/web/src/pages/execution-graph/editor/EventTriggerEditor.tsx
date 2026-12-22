import { useState } from 'react';
import { message, post } from '../../../api';
import { ErrorBanner, Field } from '../../../components';
import type { TriggerFlow } from './graph-trigger-model';

const families = {
  DEVICE: '设备事件',
  PROPERTY: '属性规则',
  PRESENCE: '上下线',
  LOG: '日志命中',
  FLOW: '执行链结果',
  DELIVERY: '构建与发布结果',
  MONITOR: '监控变化',
};
type Origin = keyof typeof families;
const required: Partial<Record<Origin, string>> = {
  PROPERTY: 'telemetry',
  DELIVERY: 'delivery',
  LOG: 'logs',
  MONITOR: 'monitor',
};
const types: Record<Origin, string[]> = {
  DEVICE: ['device.button'],
  PROPERTY: ['property.triggered', 'property.recovered', 'property.reminder', 'property.changed'],
  PRESENCE: ['node.online', 'node.offline'],
  LOG: ['log.failed'],
  MONITOR: ['service.recovered'],
  FLOW: ['flow.succeeded', 'flow.failed', 'flow.cancelled'],
  DELIVERY: ['build', 'release', 'rollback'].flatMap((x) =>
    ['succeeded', 'failed', 'cancelled'].map((v) => x + '.' + v),
  ),
};
const typeLabels: Record<string, string> = {
  'property.triggered': '持续超限',
  'property.recovered': '恢复',
  'property.reminder': '重复提醒',
  'property.changed': '值变化',
  'node.online': '上线',
  'node.offline': '离线',
};
type Source = { id: string; name: string };
type Cap = { id: string; version: number };
type Grant = Source & {
  fields?: string[];
  targets: Source[];
  capability: Cap;
  properties: { id: string; field: string; revision: number }[];
};
type Spec = {
  name: string;
  flowId: string;
  version: number;
  origin: Origin;
  eventType: string;
  typeVersion: number;
  maxAgeSeconds: number;
  reentrySeconds: number;
  roleId?: string;
  grantId?: string;
  resourceId?: string;
  field?: string;
  propertyRuleId?: string;
  sourceFlowId?: string;
};
type Decision = {
  scenes?: Record<string, { scene: { id: string; revision: number } }>;
  id: string;
  plan: string;
  targets: string[];
  steps: number;
  version: number;
  valueType?: string;
  propertyRevision?: number;
};
export type Subscription = {
  id: string;
  enabled: boolean;
  revision: number;
  count: number;
  rule: Spec;
  capability: Cap;
};
export type Catalog = {
  sceneRoles?: import('../execution-graph-definition').SceneRole[];
  grants: Grant[];
  monitors: Source[];
  items: Subscription[];
  publishedVersion: number;
  suggestedId: string;
};

export function EventTriggerEditor({
  url,
  flows,
  entry,
  modules,
  catalog,
  item,
  onClose,
}: {
  url: string;
  flows: TriggerFlow[];
  entry: string;
  modules: string[];
  catalog: Catalog;
  item?: Subscription;
  onClose: (id?: string) => void;
}) {
  const [id, setId] = useState(item?.id ?? catalog.suggestedId);
  const [draft, setDraft] = useState<Spec>(
    item?.rule ?? {
      name: '',
      flowId: entry,
      version: catalog.publishedVersion,
      origin: 'DEVICE',
      eventType: 'device.button',
      typeVersion: 1,
      maxAgeSeconds: 120,
      reentrySeconds: 30,
    },
  );
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  const [preview, setPreview] = useState<Decision>();
  function update(v: Partial<Spec>) {
    setDraft({ ...draft, ...v });
    setPreview(undefined);
    setError('');
  }
  const grant = catalog.grants.find((x) => x.id === draft.grantId);
  const property = grant?.properties?.find((x) => x.id === draft.propertyRuleId);
  const { origin } = draft;
  const project = origin === 'FLOW' || origin === 'DELIVERY';
  const log = origin === 'LOG';
  const monitor = origin === 'MONITOR' || (log && !draft.grantId && !!draft.resourceId);
  const custom = origin === 'DEVICE' || origin === 'MONITOR' || log;
  const options = (Object.keys(families) as Origin[]).filter(
    (k) => !required[k] || modules.includes(required[k]),
  );
  const request = {
    id,
    expectedRevision: item?.revision ?? 0,
    rule: { ...draft, version: catalog.publishedVersion, flowId: entry },
  };
  async function check() {
    setError('');
    setBusy(true);
    try {
      if (!preview) setPreview(await post<Decision>(url + '/preflight', request));
      else {
        await post(url, { ...request, expectedPlan: preview.plan });
        onClose(id);
      }
    } catch (err) {
      setError(message(err));
      setPreview(undefined);
    } finally {
      setBusy(false);
    }
  }
  return (
    <form
      className="graph-properties event-trigger-editor"
      onSubmit={(e) => {
        e.preventDefault();
        void check();
      }}
    >
      {item ? (
        <small className="cell-detail">规则编号 {id}</small>
      ) : (
        <Field label="事件规则编号">
          <input
            required
            pattern="ev-[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}"
            value={id}
            onChange={(e) => {
              setId(e.target.value);
              setPreview(undefined);
            }}
          />
        </Field>
      )}
      <p className="field-note">
        自动动作授权须绑定此编号和入口 {entry}。如已预留编号，请粘贴原编号再预检。
      </p>
      <Field label="订阅名称">
        <input
          value={draft.name}
          required
          maxLength={100}
          onChange={(e) => update({ name: e.target.value })}
        />
      </Field>
      <Field label="事件来源">
        <select
          value={origin}
          onChange={(e) => {
            const key = e.target.value as Origin;
            update({
              origin: key,
              eventType: types[key][0],
              typeVersion: 1,
              resourceId: undefined,
              grantId: undefined,
              roleId: undefined,
              propertyRuleId: undefined,
              field: undefined,
              sourceFlowId: undefined,
            });
          }}
        >
          {options.map((k) => (
            <option key={k} value={k}>
              {families[k]}
            </option>
          ))}
        </select>
      </Field>
      {!project && origin !== 'MONITOR' && (
        <Field label="订阅授权">
          <select
            required
            value={monitor ? 'monitor:' + draft.resourceId : (draft.grantId ?? '')}
            onChange={(e) => {
              const v = e.target.value;
              const mon = v.startsWith('monitor:');
              update({
                roleId: undefined,
                grantId: mon ? undefined : v || undefined,
                resourceId: mon ? v.slice(8) : undefined,
                propertyRuleId: undefined,
                field: undefined,
              });
            }}
          >
            <option value="">选择当前账号的订阅授权</option>
            {catalog.grants.map((g) => (
              <option key={g.id} value={g.id}>
                {g.name} · {g.capability.id} v{g.capability.version} · {g.id.slice(0, 8)}
              </option>
            ))}
            {log &&
              catalog.monitors?.map((m) => (
                <option key={m.id} value={'monitor:' + m.id}>
                  监控 · {m.name}
                </option>
              ))}
          </select>
        </Field>
      )}
      {grant && !!catalog.sceneRoles?.some((r) => r.operations.includes('SUBSCRIBE')) && (
        <Field label="事件来源角色" hint="逐个来源预检。运行时只选择上报设备唯一归属的实例。">
          <select
            value={draft.roleId ?? ''}
            onChange={(e) => update({ roleId: e.target.value || undefined })}
          >
            <option value="">不按场景分配</option>
            {catalog.sceneRoles
              .filter(
                (r) =>
                  r.operations.includes('SUBSCRIBE') &&
                  r.capability?.id === grant.capability.id &&
                  r.capability.version === grant.capability.version,
              )
              .map((r) => (
                <option key={r.id} value={r.id}>
                  {r.name}
                </option>
              ))}
          </select>
        </Field>
      )}
      {origin === 'MONITOR' && (
        <Field label="监控资源">
          <select
            required
            value={draft.resourceId ?? ''}
            onChange={(e) => update({ resourceId: e.target.value })}
          >
            <option value="">选择项目监控</option>
            {catalog.monitors?.map((m) => (
              <option key={m.id} value={m.id}>
                {m.name}
              </option>
            ))}
          </select>
        </Field>
      )}
      {grant && grant.targets.length > 1 && (
        <Field label="来源成员">
          <select
            value={draft.resourceId ?? ''}
            onChange={(e) => update({ resourceId: e.target.value || undefined })}
          >
            <option value="">全部授权成员（{grant.targets.length}）</option>
            {grant.targets.map((m) => (
              <option key={m.id} value={m.id}>
                {m.name}
              </option>
            ))}
          </select>
        </Field>
      )}
      {project && (
        <Field label="来源入口">
          <select
            value={draft.sourceFlowId ?? ''}
            onChange={(e) => update({ sourceFlowId: e.target.value || undefined })}
          >
            <option value="">项目内全部入口</option>
            {flows.map((f) => (
              <option key={f.id} value={f.id}>
                {f.name}
              </option>
            ))}
          </select>
        </Field>
      )}
      {origin === 'PROPERTY' && (
        <Field label="属性规则">
          <select
            required
            value={draft.propertyRuleId ?? ''}
            onChange={(e) => {
              const p = grant?.properties?.find((x) => x.id === e.target.value);
              update({ propertyRuleId: p?.id, field: p?.field });
            }}
          >
            <option value="">选择已启用的规则</option>
            {grant?.properties?.map((r) => (
              <option key={r.id} value={r.id}>
                {r.field} · 修订 {r.revision} · {r.id.slice(0, 8)}
              </option>
            ))}
          </select>
        </Field>
      )}
      <Field label="订阅事件类型">
        {custom ? (
          <input
            value={draft.eventType}
            required
            maxLength={128}
            onChange={(e) => update({ eventType: e.target.value })}
          />
        ) : (
          <select value={draft.eventType} onChange={(e) => update({ eventType: e.target.value })}>
            {types[origin].map((k) => (
              <option key={k} value={k}>
                {typeLabels[k] ? typeLabels[k] + ' · ' : ''}
                {k}
              </option>
            ))}
          </select>
        )}
      </Field>
      {custom && origin !== 'MONITOR' && (
        <Field label="事件版本">
          <input
            type="number"
            min={1}
            max={1000000}
            required
            value={draft.typeVersion || ''}
            onChange={(e) => update({ typeVersion: Number(e.target.value) })}
          />
        </Field>
      )}
      {grant && (origin === 'DEVICE' || origin === 'PROPERTY') && (
        <Field label="只读映射字段">
          <select
            value={draft.field ?? ''}
            onChange={(e) => update({ field: e.target.value || undefined })}
          >
            <option value="">仅接收事件信息</option>
            {(grant.fields ?? [])
              .filter((k) => !property || k === property.field)
              .map((k) => (
                <option key={k} value={k}>
                  {k}
                </option>
              ))}
          </select>
        </Field>
      )}
      <Field label="有效期（秒）">
        <input
          type="number"
          required
          min={1}
          max={120}
          value={draft.maxAgeSeconds || ''}
          onChange={(e) => update({ maxAgeSeconds: Number(e.target.value) })}
        />
      </Field>
      <Field label="同一资源重入间隔（秒）">
        <input
          type="number"
          required
          min={0}
          max={86400}
          value={draft.reentrySeconds}
          onChange={(e) => update({ reentrySeconds: Number(e.target.value) })}
        />
      </Field>
      {preview && (
        <div role="status">
          <strong>
            平台执行 · v{preview.version} · {preview.steps} 个步骤
          </strong>
          <p>
            来源 {preview.targets.length} 个
            {preview.valueType ? ' · 只读字段 EVENT.' + preview.valueType.toLowerCase() : ''}
          </p>
          {preview.scenes && (
            <details>
              <summary>来源与实例映射</summary>
              {Object.entries(preview.scenes).map(([k, v]) => (
                <p key={k}>
                  {grant?.targets.find((t) => t.id === k)?.name ?? k} → {v.scene.id} · 修订{' '}
                  {v.scene.revision}
                </p>
              ))}
            </details>
          )}
          <small>仅在当前发布版本生效。重新发布后需再次预检。</small>
        </div>
      )}
      <ErrorBanner error={error} />
      <div className="heading-actions">
        <button className="button primary small" disabled={busy}>
          {preview ? '确认启用订阅' : '预检事件规则'}
        </button>
        <button
          type="button"
          className="button secondary small"
          disabled={busy}
          onClick={() => onClose()}
        >
          取消
        </button>
      </div>
    </form>
  );
}
