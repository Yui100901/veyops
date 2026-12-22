import { createContext, useContext } from 'react';
import { useResource } from '../../api';
import { effectiveNodeType, type GraphNode, type GraphCatalog } from './execution-graph-definition';

type Catalog = ReturnType<typeof useResource<GraphCatalog>>;
export const StepCatalog = createContext<Catalog | undefined>(undefined);
export function useStepCatalog(path?: string) {
  const shared = useContext(StepCatalog);
  const local = useResource<GraphCatalog>(shared || !path ? null : path + '/catalog');
  return shared ?? local;
}

export function stepOf(catalog: GraphCatalog | undefined, node: GraphNode) {
  return catalog?.steps?.find(
    (step) => step.type === effectiveNodeType(node) && step.version === (node.stepVersion ?? 1),
  );
}
export function unavailableSteps(catalog: GraphCatalog | undefined, nodes: GraphNode[]) {
  if (!catalog?.steps) return [];
  return nodes.flatMap((node) => {
    const step = stepOf(catalog, node);
    const reason = step
      ? step.unavailable
      : '未注册步骤 ' + effectiveNodeType(node) + ' v' + (node.stepVersion ?? 1);
    return reason ? [node.name + ' · ' + reason] : [];
  });
}

export function StepFields({
  node,
  patch,
  output,
}: {
  node: GraphNode;
  patch?: (update: Partial<GraphNode>) => void;
  output?: Record<string, unknown>;
}) {
  const catalog = useContext(StepCatalog);
  const step = stepOf(catalog?.data, node);
  if (!step)
    return (
      <p className="field-note">
        步骤 {effectiveNodeType(node)} v{node.stepVersion ?? 1} 的定义不可用。
      </p>
    );
  const change = (key: string, value?: string | number | boolean) => {
    const settings = { ...node.settings };
    if (value === undefined) delete settings[key];
    else settings[key] = value;
    patch?.({ settings });
  };
  return (
    <div className="graph-fields">
      <p className="field-note">
        {step.label} · {step.provider} v{step.version}
        {step.unavailable && ' · ' + step.unavailable}
      </p>
      {step.editor === 'FIELDS' &&
        step.inputs
          .filter((f) => !node.reads?.some((r) => r.as === f.key))
          .map((f) => {
            const value = node.settings?.[f.key];
            return (
              <label key={f.key} className="field">
                {f.label}
                {f.required ? ' *' : ''}
                {!patch ? (
                  <strong>{String(value ?? '未填写')}</strong>
                ) : f.type === 'BOOLEAN' ? (
                  <select
                    value={String(value ?? '')}
                    onChange={(e) =>
                      change(f.key, e.target.value === '' ? undefined : e.target.value === 'true')
                    }
                  >
                    <option value="">未设置</option>
                    <option value="true">是</option>
                    <option value="false">否</option>
                  </select>
                ) : (
                  <input
                    type={f.type === 'NUMBER' ? 'number' : 'text'}
                    step={f.type === 'NUMBER' ? 'any' : undefined}
                    maxLength={4096}
                    value={String(value ?? '')}
                    onChange={(e) =>
                      change(
                        f.key,
                        e.target.value === ''
                          ? undefined
                          : f.type === 'NUMBER'
                            ? e.target.valueAsNumber
                            : e.target.value,
                      )
                    }
                  />
                )}
              </label>
            );
          })}
      {step.editor === 'FIELDS' &&
        step.outputs.map((f) => (
          <div className="field-note" key={f.key}>
            输出 {f.label} · {f.type}
            {output && ' · ' + (f.sensitive ? '已隐藏' : String(output[f.key] ?? '无数据'))}
          </div>
        ))}
    </div>
  );
}
