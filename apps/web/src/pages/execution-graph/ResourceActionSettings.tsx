import { Field, Status } from '../../components';
import type { NodeActionPolicy, NodeBatch } from '../../models';
import type { ActionGrant, GraphNode, ResourceAction } from './execution-graph-definition';
import { useStepCatalog } from './StepProvider';
import { BatchList } from '../nodes/BatchList';

function initialPolicy(strategy: NodeActionPolicy['strategy'], timeout: number): NodeActionPolicy {
  return {
    strategy,
    receiptTimeoutSeconds: timeout,
    maxParallel: strategy === 'SEQUENTIAL' ? 1 : 4,
    failurePolicy: strategy === 'PARALLEL' ? 'CONTINUE' : 'STOP',
    ...(strategy === 'BATCHED' ? { batchSize: 5, successPercent: 100, canary: true } : {}),
  };
}

function actionFor(g: ActionGrant): ResourceAction {
  const c = g.capability;
  return {
    grantId: g.grantId,
    target: g.ref.kind === 'NODE' ? { nodeId: g.ref.id } : { groupId: g.ref.id },
    capability: { key: c.key, version: c.version },
    timeoutSeconds: 300,
    policy: initialPolicy('SEQUENTIAL', Math.min(c.timeoutSeconds, 30)),
    parameters: Object.fromEntries(
      c.fields
        .filter((f) => f.required && g.allowed[f.key]?.length === 1)
        .map((f) => [f.key, g.allowed[f.key][0]]),
    ),
  };
}

export function ResourceActionSettings({
  node,
  patch,
}: {
  node: GraphNode;
  patch?: (fields: Partial<GraphNode>) => void;
}) {
  const catalog = useStepCatalog().data;
  const grants = catalog?.actionGrants ?? [];
  const roles = (catalog?.sceneRoles ?? []).filter(
    (r) => r.kind === 'NODE' && r.operations.some((p) => p === 'CONTROL' || p === 'AUTOMATE'),
  );
  const cfg = node.resourceAction;
  const g = grants.find((a) => a.grantId === cfg?.grantId);
  const role = roles.find((r) => r.id === cfg?.roleId);
  const group = g?.ref.kind === 'NODE_GROUP' || (!!role && role.max > 1);
  const d = cfg?.target?.dynamic;
  const policy = cfg?.policy ?? initialPolicy('PARALLEL', 30);
  const change = (p: Partial<ResourceAction>) =>
    cfg && patch?.({ resourceAction: { ...cfg, ...p } });
  const update = (p: Partial<NodeActionPolicy>) => change({ policy: { ...policy, ...p } });
  return (
    <fieldset disabled={!patch} data-graph-node-field="resourceAction" className="graph-fields">
      <legend>执行资源行为</legend>
      <Field label="已授权资源与能力">
        <select
          value={cfg?.roleId ? 'role:' + cfg.roleId : (cfg?.grantId ?? '')}
          onChange={(e) => {
            const selected = grants.find((a) => a.grantId === e.target.value);
            const role = roles.find((r) => 'role:' + r.id === e.target.value);
            if (role?.capability) {
              patch?.({
                resourceAction: {
                  roleId: role.id,
                  capability: { key: role.capability.id, version: role.capability.version },
                  parameters: {},
                  timeoutSeconds: 300,
                },
                reads: undefined,
              });
              return;
            }
            patch?.({
              resourceAction: selected ? actionFor(selected) : undefined,
              reads: undefined,
            });
          }}
        >
          <option value="">选择资源和能力版本</option>
          {roles.map((r) => (
            <option key={r.id} value={'role:' + r.id}>
              角色 · {r.name} · {r.capability?.id} v{r.capability?.version}
            </option>
          ))}
          {cfg && !g && !role && (
            <option value={cfg.roleId ? 'role:' + cfg.roleId : cfg.grantId}>
              {cfg.capability.key} v{cfg.capability.version} · 授权不可用
            </option>
          )}
          {grants.map((a) => (
            <option key={a.grantId} value={a.grantId}>
              {a.name} · {a.capability.name} v{a.capability.version} ·{' '}
              {a.purpose === 'CONTROL' ? '手动运行' : '自动规则 ' + a.ruleId}
            </option>
          ))}
        </select>
      </Field>
      {!g && !role && (
        <p className="field-note">
          请先为当前账号授予本项目的控制或自动执行权限。绑定和凭据由节点管理。
        </p>
      )}
      {role && cfg && (
        <>
          <p className="field-note">
            由场景实例提供 {role.min} 至 {role.max} 个目标。运行时核对各项授权与取值。
          </p>
          {Object.entries(role.inputs ?? {})
            .filter(([key]) => !node.reads?.some((r) => r.as === key))
            .map(([key, type]) => {
              const value = cfg.parameters[key];
              const set = (raw: string) => {
                const parameters = { ...cfg.parameters };
                if (!raw) delete parameters[key];
                else
                  parameters[key] =
                    type === 'boolean'
                      ? raw === 'true'
                      : type === 'integer' || type === 'number'
                        ? Number(raw)
                        : raw;
                change({ parameters });
              };
              return (
                <Field key={key} label={key + ' · ' + type}>
                  {type === 'boolean' ? (
                    <select value={String(value ?? '')} onChange={(e) => set(e.target.value)}>
                      <option value="">选择输入值</option>
                      <option value="true">是</option>
                      <option value="false">否</option>
                    </select>
                  ) : (
                    <input
                      type={type === 'integer' || type === 'number' ? 'number' : 'text'}
                      step={type === 'integer' ? 1 : 'any'}
                      value={String(value ?? '')}
                      onChange={(e) => set(e.target.value)}
                    />
                  )}
                </Field>
              );
            })}
          {role.max === 1 && Object.keys(role.outputs ?? {}).length > 0 && (
            <Field label="单节点结果字段">
              <select
                value={cfg.outputField ?? ''}
                onChange={(e) => change({ outputField: e.target.value || undefined })}
              >
                <option value="">仅输出状态和计数</option>
                {Object.keys(role.outputs ?? {}).map((k) => (
                  <option key={k}>{k}</option>
                ))}
              </select>
            </Field>
          )}
        </>
      )}
      {g && cfg && (
        <>
          <p className="field-note">
            {g.purpose === 'CONTROL' ? '手动确认后运行' : '仅限已授权规则和入口 ' + g.entryId} ·{' '}
            {g.count} 个节点 · {g.capability.key} v{g.capability.version}
          </p>
          {group && (
            <>
              <Field label="操作范围">
                <select
                  value={d ? 'dynamic' : 'group'}
                  onChange={(e) =>
                    change({
                      target:
                        e.target.value === 'group'
                          ? { groupId: g.ref.id }
                          : { dynamic: { typeId: g.typeId, groupId: g.ref.id } },
                    })
                  }
                >
                  <option value="group">完整节点组</option>
                  <option value="dynamic">在组内按类型和标签筛选</option>
                </select>
              </Field>
              {d && (
                <Field label={'类型 ' + d.typeId + ' · 同时满足以下标签'}>
                  <input
                    placeholder="多个标签用逗号分隔"
                    value={d.tags?.join(',') ?? ''}
                    onChange={(e) =>
                      change({
                        target: {
                          dynamic: {
                            ...d,
                            tags: e.target.value
                              ? e.target.value.split(/[,，]/).map((s) => s.trim())
                              : [],
                          },
                        },
                      })
                    }
                  />
                </Field>
              )}
            </>
          )}
          {g.capability.fields
            .filter((f) => g.allowed[f.key]?.length && !node.reads?.some((r) => r.as === f.key))
            .map((f) => (
              <Field
                key={f.key}
                label={f.label + (f.required ? ' *' : '') + (f.unit ? ' · ' + f.unit : '')}
              >
                <select
                  value={JSON.stringify(cfg.parameters[f.key]) ?? ''}
                  onChange={(e) => {
                    const parameters = { ...cfg.parameters };
                    if (!e.target.value) delete parameters[f.key];
                    else parameters[f.key] = JSON.parse(e.target.value);
                    change({ parameters });
                  }}
                >
                  <option value="">选择授权值</option>
                  {g.allowed[f.key].map((v) => (
                    <option value={JSON.stringify(v)} key={JSON.stringify(v)}>
                      {typeof v === 'boolean' ? (v ? '是' : '否') : String(v)}
                    </option>
                  ))}
                </select>
              </Field>
            ))}
          {!group && !!g.capability.result?.length && (
            <Field label="单节点结果字段">
              <select
                value={cfg.outputField ?? ''}
                onChange={(e) => change({ outputField: e.target.value || undefined })}
              >
                <option value="">仅输出状态和计数</option>
                {g.capability.result
                  .filter((f) => f.type !== 'credential')
                  .map((f) => (
                    <option key={f.key} value={f.key}>
                      {f.label} · {f.type}
                    </option>
                  ))}
              </select>
            </Field>
          )}
        </>
      )}
      {(g || role) && cfg && (
        <>
          {group && (
            <>
              <Field label="群控策略">
                <select
                  value={policy.strategy}
                  onChange={(e) =>
                    change({
                      policy: initialPolicy(
                        e.target.value as NodeActionPolicy['strategy'],
                        policy.receiptTimeoutSeconds ?? 30,
                      ),
                    })
                  }
                >
                  <option value="SEQUENTIAL">逐台执行</option>
                  <option value="PARALLEL">并行执行</option>
                  <option value="BATCHED">分批放行</option>
                </select>
              </Field>
              {policy.strategy !== 'SEQUENTIAL' && (
                <Field label="并发上限">
                  <input
                    type="number"
                    min={1}
                    max={10}
                    value={policy.maxParallel || ''}
                    onChange={(e) => update({ maxParallel: Number(e.target.value) })}
                  />
                </Field>
              )}
              {policy.strategy !== 'PARALLEL' && (
                <Field label="明确失败时">
                  <select
                    value={policy.failurePolicy}
                    onChange={(e) =>
                      update({ failurePolicy: e.target.value as NodeActionPolicy['failurePolicy'] })
                    }
                  >
                    <option value="STOP">停止</option>
                    <option value="CONTINUE">
                      {policy.strategy === 'BATCHED' ? '继续并核对成功率' : '继续下一台'}
                    </option>
                  </select>
                </Field>
              )}
              {policy.strategy === 'BATCHED' && (
                <>
                  <label>
                    <input
                      type="checkbox"
                      checked={!!policy.canary}
                      onChange={(e) => update({ canary: e.target.checked })}
                    />{' '}
                    首台通过后再分批
                  </label>
                  <Field label="每批节点数">
                    <input
                      type="number"
                      min={1}
                      max={100}
                      value={policy.batchSize || ''}
                      onChange={(e) => update({ batchSize: Number(e.target.value) })}
                    />
                  </Field>
                  <Field label="最低成功率（%）">
                    <input
                      type="number"
                      min={1}
                      max={100}
                      value={policy.successPercent || ''}
                      onChange={(e) => update({ successPercent: Number(e.target.value) })}
                    />
                  </Field>
                </>
              )}
            </>
          )}
          <Field label={'回执超时（1–' + (g?.capability.timeoutSeconds ?? 300) + ' 秒）'}>
            <input
              type="number"
              min={1}
              max={g?.capability.timeoutSeconds ?? 300}
              value={policy.receiptTimeoutSeconds ?? 30}
              onChange={(e) => update({ receiptTimeoutSeconds: Number(e.target.value) })}
            />
          </Field>
          <Field label="整个动作超时（秒）">
            <input
              type="number"
              min={1}
              max={604800}
              value={cfg.timeoutSeconds || ''}
              onChange={(e) => change({ timeoutSeconds: Number(e.target.value) })}
            />
          </Field>
          <p className="field-note">
            输出完成状态、成功与失败数、批次和逐台结果。超时或取消会停止未发目标，已发未明的操作需人工核实。
          </p>
        </>
      )}
    </fieldset>
  );
}

export function ActionReceipt({
  output,
  task,
}: {
  output?: Record<string, unknown>;
  task?: string;
}) {
  const ops = output?.operations as
    { operationId: string; nodeName: string; status: string }[] | undefined;
  if (!ops?.length || !task) return null;
  return (
    <section className="graph-field-card">
      <strong>
        逐台结果 · 成功 {String(output?.success)} / {ops.length}
      </strong>
      <BatchList rows={output?.batches as NodeBatch[]} />
      {ops.map((op) => (
        <p key={op.operationId}>
          <a
            className="text-link"
            href={'#/tasks/' + task + '?operation=' + encodeURIComponent(op.operationId)}
          >
            {op.nodeName} · {op.operationId}
          </a>{' '}
          · <Status value={op.status} />
        </p>
      ))}
    </section>
  );
}
