import { Field } from '../../components';
import { formatTime } from '../../api';
import type { Catalog, Descriptor, Value } from './model';

type Kind = NonNullable<Descriptor['property']>;
type Setter = NonNullable<Descriptor['setBy']>;
type EditorProps = {
  fields: Descriptor[];
  setFields: (v: Descriptor[]) => void;
  catalog: Catalog;
  mode: string;
  change: (v: 'SNAPSHOT' | 'DELTA') => void;
};
export function PropertyEditor({ fields, setFields, catalog, mode, change }: EditorProps) {
  return (
    <section className="node-stack">
      <Field
        label="采样模式"
        hint={
          mode === 'DELTA'
            ? '仅更新携带的字段。清除值时需提供 clear 列表。'
            : '整包更新。可选字段缺失时显示缺测。'
        }
      >
        <select value={mode} onChange={(e) => change(e.target.value as 'SNAPSHOT' | 'DELTA')}>
          <option value="SNAPSHOT">整包快照</option>
          <option value="DELTA">增量更新</option>
        </select>
      </Field>
      {fields.map((f, i) => {
        function patch(changes: Partial<Descriptor>) {
          setFields(fields.map((v, j) => (i === j ? { ...f, ...changes } : v)));
        }
        const choices = catalog.capabilities
          .filter((c) => !c.builtin && c.state === 'PUBLISHED' && c.direction === 'ACTION')
          .flatMap((c) =>
            c.fields
              .filter((p) => p.type === f.type && (p.unit ?? '') === (f.unit ?? ''))
              .map((p) => ({
                name: c.name + ' · v' + c.version + ' / ' + p.label,
                key: c.id,
                version: c.version,
                parameter: p.key,
              })),
          );
        const current = f.setBy;
        const selected = choices.findIndex(
          (v) =>
            v.key === current?.key &&
            v.version === current?.version &&
            v.parameter === current?.parameter,
        );
        const setBy = (setter: Partial<Setter>) =>
          patch({
            setBy: {
              key: '',
              version: 1,
              parameter: '',
              withinSeconds: 120,
              ...current,
              ...setter,
            },
          });
        return (
          <section className="node-stack node-property" key={i}>
            <strong>{f.label || f.key || '属性 ' + (i + 1)}</strong>
            <div className="node-field-grid">
              <Field label="属性用途">
                <select
                  value={f.property ?? 'METRIC'}
                  onChange={(e) => patch({ property: e.target.value as Kind, setBy: undefined })}
                >
                  <option value="METRIC">监测</option>
                  <option value="STATE">状态</option>
                  {f.type !== 'text' && f.type !== 'credential' && (
                    <option value="SETTING">可设置属性</option>
                  )}
                </select>
              </Field>
              <Field label="采样周期（秒）" hint="留空时沿用节点的上报周期。">
                <input
                  type="number"
                  min={1}
                  max={86400}
                  value={f.intervalSeconds ?? ''}
                  onChange={(e) =>
                    patch({ intervalSeconds: e.target.value ? Number(e.target.value) : undefined })
                  }
                />
              </Field>
              {f.property === 'SETTING' && (
                <>
                  <Field
                    label="关联动作参数"
                    required
                    hint="请选择类型、单位和取值范围相符的动作。"
                  >
                    <select
                      required
                      value={selected < 0 ? '' : String(selected)}
                      onChange={(e) => {
                        const choice = choices[Number(e.target.value)];
                        if (choice)
                          setBy({
                            key: choice.key,
                            version: choice.version,
                            parameter: choice.parameter,
                          });
                      }}
                    >
                      <option value="" disabled>
                        选择已发布的动作参数
                      </option>
                      {choices.map((v, j) => (
                        <option value={j} key={j}>
                          {v.name}
                        </option>
                      ))}
                    </select>
                  </Field>
                  <Field label="核实时限（秒）" required>
                    <input
                      type="number"
                      min={1}
                      max={86400}
                      required
                      value={current?.withinSeconds ?? 120}
                      onChange={(e) => setBy({ withinSeconds: Number(e.target.value) })}
                    />
                  </Field>
                </>
              )}
            </div>
          </section>
        );
      })}
    </section>
  );
}

export type PropertyInfo = {
  messageId?: string;
  observedAt?: number;
  receivedAt?: number;
  freshness: string;
  quality: string;
  protocol?: string;
  historical?: boolean;
  retained?: boolean;
  intervalSeconds?: number;
  origin?: string;
};
export type Check = {
  id: string;
  version: number;
  key: string;
  state: string;
  expected: Value;
  measured?: Value;
  operationId: string;
  taskId: string;
  observedAt?: number;
  verifyBy?: number;
  messageId?: string;
  progress?: number;
};
const states: Record<string, string> = {
  PENDING: '等待下发',
  DISPATCHING: '已发送',
  ACCEPTED: '设备已受理',
  EXECUTING: '设备执行中',
  AWAITING_SAMPLE: '等待实测',
  VERIFIED: '已核实一致',
  MISMATCH: '实测不一致',
  SUPERSEDED: '已有后续操作',
  TIMEOUT: '核实超时',
  FAILED: '执行失败',
  CANCELLED: '已取消',
  NEEDS_ATTENTION: '需人工核实',
};
const qualities: Record<string, string> = {
  GOOD: '有效',
  BAD: '无效',
  UNCERTAIN: '不确定',
  CLEARED: '已清除',
  MISSING: '缺测',
};
export function PropertyEvidence({
  info,
  checks,
  unit,
}: {
  info?: PropertyInfo;
  checks: Check[];
  unit?: string;
}) {
  const current = checks[0];
  function show(v: Value) {
    return typeof v === 'boolean'
      ? v
        ? '是'
        : '否'
      : String(v) + (unit ? (unit === '%' ? '' : ' ') + unit : '');
  }
  return (
    <>
      {info?.observedAt && (
        <div className="node-dim">
          <small>
            {info.protocol} · {qualities[info.quality]}
            {info.freshness === 'STALE' ? ' · 采样超时' : ''}
            {info.historical ? ' · 离线补传' : ''}
            {info.retained ? ' · 保留快照' : ''} · 采集 {formatTime(info.observedAt)} · 接收{' '}
            {formatTime(info.receivedAt)}
          </small>
        </div>
      )}
      {info?.origin && <small>来源 {info.origin}</small>}
      {current && (
        <details className="node-evidence">
          <summary>
            期望 {show(current.expected)} · {states[current.state] ?? current.state}
            {current.progress != null ? ' · ' + current.progress + '%' : ''}
          </summary>
          {checks.map((row) => (
            <div className="node-stack node-note" key={row.operationId}>
              <strong>
                期望 {show(row.expected)} · {states[row.state] ?? row.state}
              </strong>
              {row.measured != null ? (
                <span>
                  实测 {show(row.measured)} · 采集 {formatTime(row.observedAt)} · 消息{' '}
                  {row.messageId}
                </span>
              ) : row.verifyBy ? (
                <span>核实截止 {formatTime(row.verifyBy)}</span>
              ) : null}
              <small>操作 {row.operationId}</small>
            </div>
          ))}
        </details>
      )}
    </>
  );
}
