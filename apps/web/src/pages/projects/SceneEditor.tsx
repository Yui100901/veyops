import { useState } from 'react';
import { useResource } from '../../api';
import { ErrorBanner, Field, Form, Modal } from '../../components';
import type { ManagedUser, ProjectDetail } from '../../models';
import type { Capability, Descriptor } from '../nodes/model';
import type { SceneRole } from '../execution-graph/execution-graph-definition';
import type { ResourceCatalog } from '../access/resource-access';
import type { ResourceRef } from '../../ResourceReferences';

type Binding = {
  nodeId?: string;
  groupId?: string;
  grantIds?: string[];
  environmentId?: string;
  serverId?: string;
};
export type SceneInstance = {
  id: string;
  name: string;
  userIds: string[];
  bindings: Record<string, Binding>;
};
type Grant = {
  id: string;
  name: string;
  ref: ResourceRef;
  subjectId: string;
  capability: { id: string; version: number };
  purpose: string;
  targets: string[];
  entryId?: string;
  status: string;
};
type Editor<T> = {
  initial?: T;
  onClose: () => void;
  save: (item: T) => void;
  project: ProjectDetail;
};
const labels: Record<string, string> = {
  CONTROL: '手动控制',
  AUTOMATE: '自动执行',
  SUBSCRIBE: '订阅事件',
  READ: '读取数据',
  LOG: '查看日志',
  DEPLOY: '发布',
};
const version = (c?: { id: string; version: number }) => (c ? c.id + '@' + c.version : '');
const types = (fields: Descriptor[] = []) =>
  Object.fromEntries(fields.filter((x) => x.type !== 'credential').map((x) => [x.key, x.type]));
const selected = (v: HTMLSelectElement) => Array.from(v.selectedOptions, (o) => o.value);

export function SceneRoleEditor({ initial, onClose, save, project }: Editor<SceneRole>) {
  const modules = useResource<{ enabled: string[] }>('/modules');
  const caps = useResource<Capability[]>(
    modules.data?.enabled.includes('nodes') ? '/node-capabilities' : null,
  );
  const [choice, pick] = useState(
    initial?.kind === 'ENVIRONMENT' ? 'environment' : version(initial?.capability),
  );
  const cap = caps.data?.find((c) => version(c) === choice);
  const env = choice === 'environment';
  const [ops, change] = useState<string[]>(initial?.operations ?? []);
  const eligible =
    cap?.direction === 'ACTION'
      ? ['CONTROL', ...(cap.policy?.automation ? ['AUTOMATE'] : [])]
      : ['READ', 'SUBSCRIBE', 'LOG'];
  const [error, setError] = useState('');
  const single = env || (cap?.direction === 'ACTION' && !cap.batch);
  return (
    <Modal title={initial ? '编辑资源角色' : '新建资源角色'} onClose={onClose}>
      <Form
        error={error || caps.error || modules.error}
        onCancel={onClose}
        submit="应用到草稿"
        onSubmit={(e) => {
          e.preventDefault();
          if (!env && (!cap || ops.length === 0)) {
            setError('需要选择能力及允许的操作。');
            return;
          }
          const data = new FormData(e.currentTarget);
          const value = (name: string) => String(data.get(name) ?? '').trim();
          save({
            id: value('id'),
            name: value('name'),
            kind: env ? 'ENVIRONMENT' : 'NODE',
            operations: env ? ['DEPLOY'] : ops,
            min: single ? 1 : Number(value('min')),
            max: single ? 1 : Number(value('max')),
            ...(cap && {
              capability: { id: cap.id, version: cap.version },
              inputs: cap.direction === 'ACTION' ? types(cap.fields) : {},
              outputs: types(cap.direction === 'REPORT' ? cap.fields : cap.result),
            }),
          });
        }}
      >
        <Field label="角色标识">
          <input
            name="id"
            required
            readOnly={!!initial}
            defaultValue={initial?.id}
            placeholder="thermometer"
            pattern="[a-zA-Z][a-zA-Z0-9_.\\-]{0,63}"
          />
        </Field>
        <Field label="角色名称">
          <input name="name" required defaultValue={initial?.name} />
        </Field>
        <Field label="能力及版本">
          <select
            required
            value={choice}
            onChange={(e) => {
              pick(e.target.value);
              change([]);
              setError('');
            }}
          >
            <option value="">选择已发布能力或环境</option>
            {project.workspace?.delivery && <option value="environment">已有发布环境</option>}
            {caps.data
              ?.filter((c) => c.state === 'PUBLISHED' && !c.builtin)
              .map((c) => (
                <option key={version(c)} value={version(c)}>
                  {c.name} · {c.id} v{c.version}
                </option>
              ))}
          </select>
        </Field>
        {cap && (
          <>
            <div className="workbench-actions">
              {eligible.map((k) => (
                <label key={k}>
                  <input
                    type="checkbox"
                    checked={ops.includes(k)}
                    onChange={(e) =>
                      change(e.target.checked ? [...ops, k] : ops.filter((x) => x !== k))
                    }
                  />
                  {labels[k]}
                </label>
              ))}
            </div>
            <p className="field-note">
              沿用能力的字段与类型 ·{' '}
              {[...cap.fields, ...(cap.result ?? [])]
                .filter((f) => f.type !== 'credential')
                .map((f) => f.key + ' (' + f.type + ')')
                .join('、')}
            </p>
            {!single && (
              <div className="scene-grid">
                {['min', 'max'].map((k) => (
                  <Field key={k} label={k === 'min' ? '最少数量' : '最多数量'}>
                    <input
                      name={k}
                      type="number"
                      min={1}
                      max={100}
                      required
                      defaultValue={(k === 'min' ? initial?.min : initial?.max) ?? 1}
                    />
                  </Field>
                ))}
              </div>
            )}
          </>
        )}
        {env && (
          <p className="field-note">
            每个实例选择一个已有环境与一台执行服务器。沿用原有发布权限及审批。
          </p>
        )}
      </Form>
    </Modal>
  );
}

function RoleBinding({
  role,
  value,
  set,
  grants,
  catalog,
  projectId,
}: {
  role: SceneRole;
  value?: Binding;
  set: (v: Binding) => void;
  grants: Grant[];
  catalog?: ResourceCatalog;
  projectId: string;
}) {
  const active = grants.filter(
    (g) =>
      g.status === 'ACTIVE' &&
      role.operations.includes(g.purpose) &&
      version(role.capability) === version(g.capability),
  );
  const envs = catalog?.environments.filter((e) => e.projectId === projectId) ?? [];
  const options = envs.find((e) => e.id === value?.environmentId)?.serverIds;
  const group = active.find((g) => value?.grantIds?.includes(g.id) && g.ref.kind === 'NODE_GROUP');
  return (
    <fieldset className="graph-fields">
      <legend>
        {role.name} · {role.operations.map((k) => labels[k]).join(' / ')}
      </legend>
      {role.kind === 'ENVIRONMENT' ? (
        <>
          <Field label="发布环境">
            <select
              required
              value={value?.environmentId ?? ''}
              onChange={(e) => set({ environmentId: e.target.value })}
            >
              <option value="">选择环境</option>
              {envs.map((e) => (
                <option key={e.id} value={e.id}>
                  {e.name}
                  {e.protected ? ' · 需要审批' : ''}
                </option>
              ))}
            </select>
          </Field>
          <Field label="执行服务器">
            <select
              required
              value={value?.serverId ?? ''}
              onChange={(e) => set({ ...value, serverId: e.target.value })}
            >
              <option value="">选择执行服务器</option>
              {catalog?.servers
                .filter((s) => options?.includes(s.id))
                .map((s) => (
                  <option key={s.id} value={s.id}>
                    {s.name}
                  </option>
                ))}
            </select>
          </Field>
        </>
      ) : (
        <>
          <Field
            label={role.name + '授权'}
            hint="按成员和用途选择现有授权。按住 Ctrl 或 Command 可以多选。"
          >
            <select
              multiple
              required
              size={Math.min(6, Math.max(2, active.length))}
              value={value?.grantIds ?? []}
              onChange={(e) => {
                const ids = selected(e.currentTarget);
                const g = active.find((g) => ids.includes(g.id));
                set({
                  grantIds: ids,
                  ...(g?.ref.kind === 'NODE' ? { nodeId: g.ref.id } : { groupId: g?.ref.id }),
                });
              }}
            >
              {active.map((g) => (
                <option key={g.id} value={g.id}>
                  {g.name} · {labels[g.purpose]} {g.entryId} · {g.id.slice(0, 8)}
                </option>
              ))}
            </select>
          </Field>
          {!active.length && <p className="field-note">请先在权限页配置匹配的项目授权。</p>}
          {group && role.operations.every((k) => !['CONTROL', 'AUTOMATE'].includes(k)) && (
            <Field label="来源节点">
              <select
                required
                value={value?.nodeId ?? 'group'}
                onChange={(e) =>
                  set({
                    grantIds: value?.grantIds,
                    ...(e.target.value === 'group'
                      ? { groupId: group.ref.id }
                      : { nodeId: e.target.value }),
                  })
                }
              >
                <option value="group">全组 ({group.targets.length})</option>
                {group.targets.map((id) => (
                  <option key={id} value={id}>
                    {id}
                  </option>
                ))}
              </select>
            </Field>
          )}
        </>
      )}
    </fieldset>
  );
}
export function SceneInstanceEditor({
  initial,
  onClose,
  save,
  project,
  roles,
  actor,
}: Editor<SceneInstance> & { roles: SceneRole[]; actor: string }) {
  const grants = useResource<Grant[]>(
    roles.some((r) => r.kind === 'NODE') ? '/projects/' + project.id + '/resources/grants' : null,
  );
  const catalog = useResource<ResourceCatalog>(
    roles.some((r) => r.kind === 'ENVIRONMENT') ? '/access/catalog' : null,
  );
  const users = useResource<ManagedUser[]>('/users');
  const [userIds, chooseUsers] = useState(initial?.userIds ?? [actor]);
  const [bindings, bind] = useState(initial?.bindings ?? {});
  return (
    <Modal title={initial ? '编辑场景实例' : '新建场景实例'} onClose={onClose}>
      <ErrorBanner error={grants.error || users.error || catalog.error} />
      <Form
        onCancel={onClose}
        submit="应用到草稿"
        onSubmit={(e) => {
          e.preventDefault();
          const data = new FormData(e.currentTarget);
          save({
            id: String(data.get('id')).trim(),
            name: String(data.get('name')).trim(),
            userIds,
            bindings: Object.fromEntries(roles.map((r) => [r.id, bindings[r.id]])),
          });
        }}
      >
        <Field label="实例标识">
          <input
            name="id"
            required
            readOnly={!!initial}
            defaultValue={initial?.id}
            maxLength={64}
            placeholder="101"
          />
        </Field>
        <Field label="实例名称">
          <input name="name" required defaultValue={initial?.name} placeholder="一楼会议室" />
        </Field>
        <Field label="获准的成员">
          <select
            multiple
            size={3}
            required
            value={userIds}
            onChange={(e) => chooseUsers(selected(e.currentTarget))}
          >
            {users.data
              ?.filter((u) => u.role !== 'VIEWER' && u.status === 'ACTIVE')
              .map((u) => (
                <option key={u.id} value={u.id}>
                  {u.username}
                </option>
              ))}
          </select>
        </Field>
        {roles.map((r) => (
          <RoleBinding
            key={r.id}
            role={r}
            value={bindings[r.id]}
            set={(next) => bind({ ...bindings, [r.id]: next })}
            grants={grants.data?.filter((g) => userIds.includes(g.subjectId)) ?? []}
            catalog={catalog.data}
            projectId={project.id}
          />
        ))}
      </Form>
    </Modal>
  );
}
