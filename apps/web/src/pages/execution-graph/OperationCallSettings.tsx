import { Field } from '../../components';
import { ParameterControl } from './EntryParameters';
import { useStepCatalog } from './StepProvider';
import { upstream } from './RuntimeReads';
import type {
  OperationValues,
  ProjectOperation,
  GraphCanvas,
  GraphNode,
} from './execution-graph-definition';
import type { SimplifiedPublicPlan } from './simplified-flow';

export function OperationFields({
  operation,
  parameters,
  sceneId,
  skip = [],
  change,
  disabled,
}: {
  operation: ProjectOperation;
  parameters: OperationValues;
  sceneId?: string;
  skip?: string[];
  disabled?: boolean;
  change: (parameters: OperationValues, sceneId?: string) => void;
}) {
  return (
    <>
      {operation.requiresScene && (
        <Field label="操作场景">
          <select
            required
            value={sceneId ?? ''}
            disabled={disabled}
            onChange={(e) => change(parameters, e.target.value || undefined)}
          >
            <option value="">请选择场景实例</option>
            {operation.scenes?.map((s) => (
              <option key={s.id} value={s.id}>
                {s.name} · {s.id}
              </option>
            ))}
          </select>
        </Field>
      )}
      {operation.parameters
        ?.filter((p) => !skip.includes(p.key))
        .map((p) => (
          <ParameterControl
            key={p.key}
            param={p}
            value={parameters[p.key]}
            disabled={disabled}
            change={(v) => {
              const next = { ...parameters };
              if (v === undefined) delete next[p.key];
              else next[p.key] = v;
              change(next, sceneId);
            }}
          />
        ))}
    </>
  );
}

export function OperationCallSettings({
  node,
  canvas,
  patch,
}: {
  node: GraphNode;
  canvas: GraphCanvas;
  patch?: (fields: Partial<GraphNode>) => void;
}) {
  const catalog = useStepCatalog().data;
  const starts = upstream(canvas, node).filter((n) => n.type === 'START');
  const candidates =
    catalog?.operations?.filter((o) => starts.every((s) => o.callerFlowIds?.includes(s.id))) ?? [];
  const call = node.operationCall;
  const operation = candidates.find(
    (o) => o.id === call?.operationId && o.revision === call.revision,
  );
  return (
    <div className="graph-fields">
      <Field label="调用项目操作">
        <select
          value={operation?.id ?? ''}
          disabled={!patch}
          onChange={(e) => {
            const o = candidates.find((v) => v.id === e.target.value);
            if (o)
              patch?.({
                operationCall: {
                  operationId: o.id,
                  revision: o.revision,
                  outputs: o.outputs,
                  parameters: {},
                },
                flowId: undefined,
                reads: undefined,
              });
          }}
        >
          <option value="">选择允许此入口调用的操作</option>
          {candidates.map((o) => (
            <option key={o.id} value={o.id}>
              {o.name} · v{o.version} · 修订 {o.revision}
            </option>
          ))}
        </select>
      </Field>
      {call && !operation && (
        <p className="field-note" role="alert">
          操作 {call.operationId} 修订 {call.revision} 已变化或不可用，请重新选择。
        </p>
      )}
      {!candidates.length && (
        <p className="field-note">
          请先在项目操作里授权此成员及开始节点。
          {starts.map((s) => s.name + ' · ' + s.id).join('、')}
        </p>
      )}
      {operation && call && (
        <>
          <p className="field-note">
            {operation.description} · 目标项目 {operation.projectId} · 入口 {operation.flowId} ·
            超时 {operation.timeoutSeconds} 秒
          </p>
          <OperationFields
            operation={operation}
            parameters={call.parameters}
            sceneId={call.sceneId}
            skip={node.reads?.map((r) => r.as)}
            change={(parameters, sceneId) =>
              patch?.({ operationCall: { ...call, parameters, sceneId } })
            }
            disabled={!patch}
          />
          <p className="field-note">
            可读结果 · {Object.keys(operation.outputs).join('、') || '仅运行状态'}
            。父链等待子运行，生产环境需独立审批。
          </p>
        </>
      )}
    </div>
  );
}

export function OperationTargets({
  plan,
  includeDevices = false,
}: {
  plan: Pick<SimplifiedPublicPlan, 'resources'>;
  includeDevices?: boolean;
}) {
  return (
    <>
      {Object.entries(plan.resources ?? {}).map(([id, p]) => {
        const op = p.operation;
        if (!op)
          return includeDevices && p.summary ? (
            <details key={id}>
              <summary>
                {p.summary.capability.name} · {p.summary.count} 个目标
              </summary>
              <ol>
                {p.summary.members.map((m) => (
                  <li key={m.id}>
                    {m.name} · {m.id}
                  </li>
                ))}
              </ol>
            </details>
          ) : null;
        return (
          <section key={id} className="graph-field-card">
            <strong>
              {op.name} · v{op.version} · 修订 {op.revision}
            </strong>
            <p>
              项目 {op.projectId} · 入口 {op.flowId}
              {op.protected ? ' · 需要独立审批' : ''}
            </p>
            {op.scene && <p>场景 {op.scene.name}</p>}
            {op.serverId && <p>服务器 {op.serverId}</p>}
            {Object.entries(op.parameters).map(([key, value]) => (
              <div key={key}>
                <code>{key}</code> · {String(value)}
              </div>
            ))}
            {op.resources && <OperationTargets plan={{ resources: op.resources }} includeDevices />}
          </section>
        );
      })}
    </>
  );
}
