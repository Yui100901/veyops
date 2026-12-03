import { Plus } from 'lucide-react';
import { DeleteIconButton, Field } from '../../components';
import type { Server, ServerGroup } from '../../models';
import { ServerSelect } from '../operations/CompactTargetPicker';

const writeActions = {
  manage_image: '管理 Docker 镜像',
  initialize_component: '初始化组件',
  execute_command: '执行命令',
  run_execution_flow: '启动已发布执行流',
  publish_source_branch: '提交评审分支',
  open_pull_request: '创建 PR',
};
type Action = keyof typeof writeActions;
export interface ActionRule {
  action: Action;
  effect: 'CONFIRM' | 'DENY';
  role?: 'OPERATOR' | 'ADMIN';
  serverId?: string;
  minimumTargets?: number;
}

export function ActionRules({
  rules,
  onChange,
  servers,
  groups,
}: {
  rules: ActionRule[];
  onChange: (rules: ActionRule[]) => void;
  servers: Server[];
  groups: ServerGroup[];
}) {
  function update(index: number, fields: Partial<ActionRule>) {
    onChange(rules.map((rule, i) => (i === index ? { ...rule, ...fields } : rule)));
  }
  return (
    <div className="form-stack">
      <h3 className="field-title">按条件限制写操作</h3>
      {rules.map((rule, index) => (
        <div className="subpanel form-card-with-actions" key={index}>
          <div className="form-grid">
            <Field label="操作">
              <select
                value={rule.action}
                onChange={(event) => {
                  const action = event.target.value as Action;
                  update(index, {
                    action,
                    ...(isRepositoryAction(action) && {
                      serverId: undefined,
                      minimumTargets: undefined,
                    }),
                  });
                }}
              >
                {Object.entries(writeActions).map(([key, label]) => (
                  <option value={key} key={key}>
                    {label}
                  </option>
                ))}
              </select>
            </Field>
            <Field label="执行角色">
              <select
                value={rule.role ?? ''}
                onChange={(event) =>
                  update(index, { role: (event.target.value as ActionRule['role']) || undefined })
                }
              >
                <option value="">全部</option>
                <option value="ADMIN">管理员</option>
                <option value="OPERATOR">运维人员</option>
              </select>
            </Field>
            {!isRepositoryAction(rule.action) && (
              <>
                <Field label="目标包含">
                  <ServerSelect
                    servers={servers}
                    groups={groups}
                    emptyText="任意服务器"
                    unavailableText="已移除的服务器"
                    value={rule.serverId ?? ''}
                    onChange={(event) =>
                      update(index, { serverId: event.target.value || undefined })
                    }
                  />
                </Field>
                <Field label="至少几台目标">
                  <input
                    type="number"
                    min="1"
                    max="100"
                    placeholder="不限"
                    value={rule.minimumTargets ?? ''}
                    onChange={(event) =>
                      update(index, {
                        minimumTargets: event.target.value ? Number(event.target.value) : undefined,
                      })
                    }
                  />
                </Field>
              </>
            )}
            <Field label="匹配时">
              <select
                value={rule.effect}
                onChange={(event) =>
                  update(index, { effect: event.target.value as ActionRule['effect'] })
                }
              >
                <option value="CONFIRM">要求确认</option>
                <option value="DENY">禁止执行</option>
              </select>
            </Field>
          </div>
          <div className="form-card-actions">
            <DeleteIconButton
              label={`删除第 ${index + 1} 条操作规则`}
              onClick={() => onChange(rules.filter((_, i) => i !== index))}
            />
          </div>
        </div>
      ))}
      <div className="actions">
        <button
          className="button secondary small add-action"
          type="button"
          disabled={rules.length >= 32}
          onClick={() =>
            onChange([...rules, { action: 'initialize_component', effect: 'CONFIRM' }])
          }
        >
          <Plus size={15} aria-hidden="true" /> 添加条件规则
        </button>
      </div>
    </div>
  );
}
function isRepositoryAction(action: Action) {
  return action === 'open_pull_request' || action === 'publish_source_branch';
}
