import { Field } from '../../components';
import {
  effectiveNodeType,
  type DataType,
  type GraphCanvas,
  type GraphNode,
  type ReadEvidence,
  type RuntimeRead,
  type Comparison,
} from './execution-graph-definition';
import { stepOf, useStepCatalog } from './StepProvider';

const qualityNames: Record<string, string> = {
  GOOD: '有效',
  MISSING: '缺测',
  STALE: '已过期',
  FAILED: '读取失败',
  SKIPPED: '分支未执行',
  UNKNOWN: '状态未知',
};
const sources = {
  STEP: '上游步骤',
  SYSTEM: '系统',
  PROJECT: '项目变量',
  PARAMETER: '开始参数',
  EVENT: '事件',
};
const typeLabel = { NUMBER: '数值', TEXT: '文本', BOOLEAN: '布尔值' };
const readID = (r: Pick<RuntimeRead, 'from' | 'key' | 'nodeId'>) =>
  [r.from, r.nodeId, r.key].join('/');

export function upstream(canvas: GraphCanvas, node: GraphNode) {
  const seen = new Set([node.id]);
  const queue = [node.id];
  for (const to of queue)
    for (const edge of canvas.edges) {
      if (edge.to === to && !seen.has(edge.from)) {
        seen.add(edge.from);
        queue.push(edge.from);
      }
    }
  return canvas.nodes.filter((n) => n.id !== node.id && seen.has(n.id));
}
export function RuntimeReads({
  canvas,
  node,
  patch,
}: {
  canvas: GraphCanvas;
  node: GraphNode;
  patch?: (fields: Partial<GraphNode>) => void;
}) {
  const catalog = useStepCatalog().data;
  const step = stepOf(catalog, node);
  const kind = effectiveNodeType(node);
  const decision = kind === 'CONDITION' && node.branch;
  const action = kind === 'RESOURCE_ACTION' && node.resourceAction;
  const grant = action && catalog?.actionGrants?.find((g) => g.grantId === action.grantId);
  const role = action && catalog?.sceneRoles?.find((r) => r.id === action.roleId);
  const call = node.operationCall;
  const operation =
    call &&
    catalog?.operations?.find((o) => o.id === call.operationId && o.revision === call.revision);
  const inputs = operation
    ? (operation.parameters ?? []).map((p) => ({
        key: p.key,
        type: p.kind === 'SELECT' ? 'TEXT' : p.kind,
      }))
    : role
      ? Object.entries(role.inputs ?? {}).map(([key, t]) => ({
          key,
          type: t === 'boolean' ? 'BOOLEAN' : t === 'integer' || t === 'number' ? 'NUMBER' : 'TEXT',
        }))
      : grant
        ? grant.capability.fields
            .filter((f) => grant.allowed[f.key]?.length)
            .map((f) => ({
              key: f.key,
              type:
                f.type === 'boolean'
                  ? 'BOOLEAN'
                  : f.type === 'integer' || f.type === 'number'
                    ? 'NUMBER'
                    : 'TEXT',
            }))
        : (step?.inputs ?? []);
  const typed = step?.editor === 'FIELDS' || !!operation || !!grant || !!role;
  const reads = node.reads ?? [];
  if ((!decision && !typed && kind !== 'LOG' && kind !== 'END') || (!patch && !reads.length))
    return null;
  const options: (Omit<RuntimeRead, 'as' | 'onMissing'> & { label: string })[] = [];
  const add = (
    from: RuntimeRead['from'],
    key: string,
    type: DataType,
    label = key,
    nodeId?: string,
  ) => options.push({ from, key, type, label, nodeId });
  for (const n of upstream(canvas, node)) {
    for (const [key, type] of Object.entries(n.operationCall?.outputs ?? {}))
      add('STEP', key, type, n.name + ' · ' + key, n.id);
    for (const f of stepOf(catalog, n)?.outputs ?? []) {
      if (f.sensitive || !['NUMBER', 'TEXT', 'BOOLEAN'].includes(f.type)) continue;
      add('STEP', f.key, f.type as DataType, n.name + ' · ' + f.label, n.id);
    }
    for (const param of n.start?.parameters ?? [])
      add('PARAMETER', param.key, param.kind === 'SELECT' ? 'TEXT' : param.kind);
  }
  for (const key of catalog?.projectFields ?? []) add('PROJECT', key, 'TEXT');
  for (const [key, type] of Object.entries(catalog?.eventFields ?? {})) add('EVENT', key, type);
  for (const key of ['VEYOPS_PROJECT_ID', 'VEYOPS_PROJECT_SLUG']) add('SYSTEM', key, 'TEXT');
  function update(next: RuntimeRead[]) {
    const remove = next.length === 0;
    const change: Partial<GraphNode> = { reads: remove ? undefined : next };
    if (decision)
      change.branch = { cases: decision.cases.map((c) => (remove ? { ...c, op: undefined } : c)) };
    if (typed) {
      const settings = { ...(call ? call.parameters : action ? action.parameters : node.settings) };
      for (const r of next) delete settings[r.as];
      if (call) change.operationCall = { ...call, parameters: settings };
      else if (action) change.resourceAction = { ...action, parameters: settings };
      else change.settings = settings;
    }
    patch?.(change);
  }
  const max = decision ? 1 : typed ? inputs.length : 16;
  const sourcesFor = (as?: string) => {
    const req = typed && inputs.find((f) => f.key === as);
    return req ? options.filter((o) => o.type === req.type) : options;
  };
  const choose = (id: string, as: string, at?: number) => {
    const option = options.find((o) => readID(o) === id);
    if (!option) return;
    const { from, type, key, nodeId } = option;
    const bound: RuntimeRead = { from, type, key, nodeId, as, onMissing: 'FAIL' };
    update(
      at === undefined
        ? [...reads, bound]
        : reads.map((r, i) => (i === at ? { ...bound, onMissing: r.onMissing } : r)),
    );
  };
  const opts = (as: string) =>
    sourcesFor(as).map((o) => (
      <option key={readID(o)} value={readID(o)}>
        {sources[o.from]} · {o.label}（{typeLabel[o.type]}）
      </option>
    ));
  return (
    <fieldset data-graph-node-field="reads" className="graph-fields">
      <legend>{decision ? '运行时判断' : kind === 'END' ? '结束输出' : '读取运行时值'}</legend>
      {reads.map((r, i) => {
        const edit = (p: Partial<RuntimeRead>) =>
          update(reads.map((x, j) => (i === j ? { ...x, ...p } : x)));
        return (
          <section className="graph-field-card" key={i}>
            <Field label="引用来源">
              <select
                disabled={!patch}
                value={readID(r)}
                onChange={(e) => choose(e.target.value, r.as, i)}
              >
                {!sourcesFor(r.as).some((o) => readID(o) === readID(r)) && (
                  <option value={readID(r)}>{r.key}（不可用）</option>
                )}
                {opts(r.as)}
              </select>
            </Field>
            {!decision && !typed && (
              <Field label="输出名称">
                <input
                  maxLength={64}
                  readOnly={!patch}
                  value={r.as}
                  onChange={(e) => edit({ as: e.target.value })}
                />
              </Field>
            )}
            <Field label="数据不可用时">
              <select
                disabled={!patch}
                value={r.onMissing}
                onChange={(e) => edit({ onMissing: e.target.value as RuntimeRead['onMissing'] })}
              >
                <option value="FAIL">停止并记录原因</option>
                {decision ? (
                  <option value="ROUTE">按数据质量选择出口</option>
                ) : (
                  !action && !call && <option value="OMIT">省略此项</option>
                )}
              </select>
            </Field>
            {r.onMissing === 'ROUTE' && (
              <p className="field-note">为缺测或过期等状态配置规则。未匹配的异常会停止执行。</p>
            )}
            {patch && (
              <button
                type="button"
                className="button secondary small"
                onClick={() => update(reads.filter((_, j) => i !== j))}
              >
                移除引用
              </button>
            )}
          </section>
        );
      })}
      {patch && reads.length < max && (
        <>
          {(typed
            ? (inputs.filter((f) => !reads.some((r) => r.as === f.key)).map((f) => f.key) ?? [])
            : [decision ? 'value' : reads.length ? 'value' + (reads.length + 1) : 'value']
          ).map((as) => (
            <Field key={as} label={typed ? '绑定 ' + as : '添加引用'}>
              <select value="" onChange={(e) => choose(e.target.value, as)}>
                <option value="">选择字段及类型</option>
                {opts(as)}
              </select>
            </Field>
          ))}
        </>
      )}
    </fieldset>
  );
}
type Rule = NonNullable<GraphNode['branch']>['cases'][number];
export function RuleEditor({
  rule,
  read,
  change,
  disabled,
}: {
  rule: Rule;
  read: RuntimeRead;
  change: (r: Partial<Rule>) => void;
  disabled: boolean;
}) {
  const op = rule.op ?? 'EQ';
  return (
    <div className="graph-fields">
      <Field label="比较方式">
        <select
          value={op}
          disabled={disabled}
          onChange={(e) =>
            change({
              op: e.target.value as Comparison,
              value:
                e.target.value === 'QUALITY' ? 'MISSING' : read.type === 'BOOLEAN' ? 'true' : '',
            })
          }
        >
          <option value="EQ">等于</option>
          <option value="NE">不等于</option>
          {read.type === 'NUMBER' && (
            <>
              <option value="GT">大于</option>
              <option value="GTE">大于等于</option>
              <option value="LT">小于</option>
              <option value="LTE">小于等于</option>
            </>
          )}
          {read.onMissing === 'ROUTE' && <option value="QUALITY">数据质量</option>}
        </select>
      </Field>
      <Field label="匹配值">
        {op === 'QUALITY' || read.type === 'BOOLEAN' ? (
          <select
            disabled={disabled}
            value={rule.value}
            onChange={(e) => change({ value: e.target.value })}
          >
            <option disabled value="">
              请选择
            </option>
            {op === 'QUALITY' ? (
              Object.entries(qualityNames)
                .filter(([q]) => q !== 'GOOD')
                .map(([q, name]) => (
                  <option key={q} value={q}>
                    {name}
                  </option>
                ))
            ) : (
              <>
                <option value="true">是</option>
                <option value="false">否</option>
              </>
            )}
          </select>
        ) : (
          <input
            type={read.type === 'NUMBER' ? 'number' : 'text'}
            step="any"
            value={rule.value}
            maxLength={500}
            readOnly={disabled}
            onChange={(e) => change({ value: e.target.value })}
          />
        )}
      </Field>
    </div>
  );
}
export function ReadReceipt({ evidence, branch }: { evidence: ReadEvidence; branch: unknown }) {
  return (
    <div className="graph-fields">
      <strong>运行时取值{typeof branch === 'string' && ' · 出口 ' + branch}</strong>
      {Object.entries(evidence).map(([name, r]) => (
        <p key={name} className="field-note">
          {name} ← {sources[r.from]} {r.nodeId && r.nodeId + '.'}
          {r.key} · {typeLabel[r.type]} · {qualityNames[r.quality] ?? r.quality}
          {r.quality === 'GOOD' && ' · ' + String(r.value)}
        </p>
      ))}
    </div>
  );
}
