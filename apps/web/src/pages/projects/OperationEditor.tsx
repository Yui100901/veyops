import { useState } from 'react';
import { api, message, post, useResource } from '../../api';
import { Field, Form, Modal } from '../../components';
import type { ManagedUser, ProjectDetail, User } from '../../models';
import type { ResourceCatalog } from '../access/resource-access';
import {
  graphKey,
  type GraphFlow,
  type ProjectOperation,
} from '../execution-graph/execution-graph-definition';
import { platformEntry } from '../execution-graph/simplified-flow';
import { entrySources } from '../execution-graph/entry-sources';

type Source = 'MANUAL' | 'FLOW_CALL';
type Caller = { projectId: string; flowId: string };
type Spec = Pick<
  ProjectOperation,
  | 'name'
  | 'description'
  | 'flowId'
  | 'version'
  | 'allowedSources'
  | 'maxConcurrent'
  | 'timeoutSeconds'
> & { callers: Caller[]; userIds: string[]; environmentId?: string; serverId?: string };
export type OperationItem = ProjectOperation & { spec?: Spec };
type Contract = { operation: ProjectOperation; contract: string };

function operationId() {
  const raw = graphKey('op').slice(3);
  return (
    'op-' +
    [
      raw.slice(0, 8),
      raw.slice(8, 12),
      '4' + raw.slice(13, 16),
      'a' + raw.slice(17, 20),
      raw.slice(20),
    ].join('-')
  );
}

export function OperationEditor({
  project,
  user,
  initial,
  path,
  close,
  saved,
}: {
  project: ProjectDetail;
  user: User;
  initial?: OperationItem;
  path: string;
  close: () => void;
  saved: () => Promise<void>;
}) {
  const graph = '/projects/' + project.id + '/execution-graph';
  const versions = useResource<{ version: number; retiredAt?: number }[]>(graph + '/versions');
  const [id, identify] = useState(() => initial?.id ?? operationId());
  const [spec, setSpec] = useState<Spec>(
    () =>
      initial?.spec ?? {
        name: '',
        description: '',
        flowId: '',
        version: 0,
        userIds: [user.id],
        allowedSources: [],
        callers: [],
        timeoutSeconds: 600,
        maxConcurrent: 1,
      },
  );
  const [review, check] = useState<Contract>();
  const [busy, wait] = useState(false);
  const [error, fail] = useState('');
  const version = spec.version || versions.data?.find((v) => !v.retiredAt)?.version;
  const publication = useResource<{ version: number; definition: { flows: GraphFlow[] } }>(
    version ? graph + '/versions/' + version : null,
  );
  const flows =
    publication.data?.version === version ? (publication.data?.definition.flows ?? []) : [];
  const flow = flows.find((f) => f.id === spec.flowId);
  const allowed = entrySources(flow?.nodes.find((n) => n.type === 'START')?.start);
  const needsServer = !!flow && !platformEntry(flow.nodes);
  const users = useResource<ManagedUser[]>('/users');
  const catalog = useResource<ResourceCatalog>(
    needsServer || spec.callers.length ? '/access/catalog' : null,
  );
  const envs =
    catalog.data?.environments.filter(
      (e) => e.projectId === project.id && e.flowIds.includes(spec.flowId),
    ) ?? [];
  const servers = envs.find((e) => e.id === spec.environmentId)?.serverIds;
  const firstCaller = () => ({ projectId: project.id, flowId: '' });
  const update = (v: Partial<Spec>) => {
    setSpec({ ...spec, ...v });
    fail('');
    check(undefined);
  };
  const caller = (i: number, v: Partial<Caller>) =>
    update({ callers: spec.callers.map((c, n) => (i === n ? { ...c, ...v } : c)) });
  const toggle = (s: Source, checked: boolean) =>
    update({
      allowedSources: checked
        ? [...spec.allowedSources, s]
        : spec.allowedSources.filter((v) => v !== s),
      callers: s === 'FLOW_CALL' ? (checked ? [firstCaller()] : []) : spec.callers,
    });
  async function submit() {
    wait(true);
    fail('');
    const b = { id, spec: { ...spec, version }, expectedRevision: initial?.revision ?? 0 };
    try {
      if (!review) {
        check(await post<Contract>(path + '/check', b));
        return;
      }
      await api(path, {
        method: 'PUT',
        body: JSON.stringify({ ...b, expectedContract: review.contract }),
      });
      await saved();
      close();
    } catch (e) {
      fail(message(e));
      check(undefined);
    } finally {
      wait(false);
    }
  }
  return (
    <Modal
      title={initial ? '编辑项目操作' : '新建项目操作'}
      description={
        initial
          ? '保存后生成新修订。引用旧修订的调用必须重新核对并发布。'
          : '选择已发布的开始节点。入口参数和结束节点的普通输出会成为操作接口。'
      }
      wide
      onClose={close}
      busy={busy}
    >
      <Form
        busy={busy}
        error={error || versions.error || publication.error || users.error || catalog.error}
        onCancel={close}
        submitDisabled={!flow || !spec.allowedSources.length || !spec.userIds.length}
        submit={review ? '保存项目操作' : '核对操作定义'}
        onSubmit={(e) => {
          e.preventDefault();
          void submit();
        }}
      >
        <div className="operation-grid">
          <Field label="操作名称">
            <input
              required
              maxLength={80}
              value={spec.name}
              onChange={(e) => update({ name: e.target.value })}
            />
          </Field>
          <Field label="操作标识">
            <input
              required
              value={id}
              readOnly={!!initial}
              onChange={(e) => {
                identify(e.target.value);
                check(undefined);
              }}
            />
          </Field>
        </div>
        <p className="field-note">
          图内调用设备前，将此操作标识用作自动执行授权的规则 ID，入口选择被调用的开始节点。
        </p>
        <Field label="说明">
          <input
            maxLength={500}
            value={spec.description}
            onChange={(e) => update({ description: e.target.value })}
          />
        </Field>
        <div className="operation-grid">
          <Field label="锁定版本">
            <select
              required
              value={version ?? ''}
              onChange={(e) =>
                update({
                  version: Number(e.target.value),
                  flowId: '',
                  allowedSources: [],
                  callers: [],
                  environmentId: undefined,
                  serverId: undefined,
                })
              }
            >
              {!versions.data?.some((v) => !v.retiredAt) && (
                <option value="">请先发布执行图</option>
              )}
              {versions.data?.map((v) => (
                <option key={v.version} disabled={!!v.retiredAt} value={v.version}>
                  v{v.version}
                  {v.retiredAt ? ' · 已停用' : ''}
                </option>
              ))}
            </select>
          </Field>
          <Field label="已发布入口">
            <select
              required
              value={spec.flowId}
              onChange={(e) =>
                update({
                  flowId: e.target.value,
                  allowedSources: [],
                  callers: [],
                  environmentId: undefined,
                  serverId: undefined,
                })
              }
            >
              <option value="">选择开始节点</option>
              {flows
                .filter((f) => f.model === 'FLOW_V2')
                .map((f) => (
                  <option key={f.id} value={f.id}>
                    {f.name} · {f.id}
                  </option>
                ))}
            </select>
          </Field>
        </div>
        {needsServer && (
          <div className="operation-grid">
            <Field label="发布环境">
              <select
                required
                value={spec.environmentId ?? ''}
                onChange={(e) => update({ environmentId: e.target.value, serverId: undefined })}
              >
                <option value="">选择包含该入口的环境</option>
                {envs.map((e) => (
                  <option key={e.id} value={e.id}>
                    {e.name}
                    {e.protected ? ' · 独立审批' : ''}
                  </option>
                ))}
              </select>
            </Field>
            <Field label="执行服务器">
              <select
                required
                value={spec.serverId ?? ''}
                onChange={(e) => update({ serverId: e.target.value })}
              >
                <option value="">选择固定目标</option>
                {catalog.data?.servers
                  .filter((s) => servers?.includes(s.id))
                  .map((s) => (
                    <option key={s.id} value={s.id}>
                      {s.name}
                    </option>
                  ))}
              </select>
            </Field>
          </div>
        )}
        <div className="operation-grid">
          <Field label="可见和调用成员">
            <select
              multiple
              required
              value={spec.userIds}
              onChange={(e) =>
                update({ userIds: Array.from(e.target.selectedOptions, (v) => v.value) })
              }
            >
              {users.data
                ?.filter((u) => u.status === 'ACTIVE' && !u.restricted && u.role !== 'VIEWER')
                .map((u) => (
                  <option key={u.id} value={u.id}>
                    {u.username}
                  </option>
                ))}
            </select>
          </Field>
          <div className="graph-fields">
            <Field label="调用超时（秒）">
              <input
                type="number"
                min={1}
                max={604800}
                required
                value={spec.timeoutSeconds || ''}
                onChange={(e) => update({ timeoutSeconds: Number(e.target.value) })}
              />
            </Field>
            <Field label="并发上限">
              <input
                type="number"
                min={1}
                max={32}
                required
                value={spec.maxConcurrent || ''}
                onChange={(e) => update({ maxConcurrent: Number(e.target.value) })}
              />
            </Field>
          </div>
        </div>
        <div className="operation-sources">
          <strong>允许来源</strong>
          {(['MANUAL', 'FLOW_CALL'] as const).map((s) => (
            <label key={s}>
              <input
                type="checkbox"
                disabled={!flow || !allowed.includes(s)}
                checked={spec.allowedSources.includes(s)}
                onChange={(e) => toggle(s, e.target.checked)}
              />
              {s === 'FLOW_CALL' ? '图内调用' : '手动调用'}
            </label>
          ))}
        </div>
        {flow && !allowed.some((s) => s === 'MANUAL' || s === 'FLOW_CALL') && (
          <p>该版本的入口没有开放手动或流程调用。</p>
        )}
        {spec.allowedSources.includes('FLOW_CALL') && (
          <>
            <p className="field-note">
              仅下列项目及开始节点可以调用。跨项目需逐条添加，调用时继续核验原成员的资源权限。
            </p>
            {spec.callers.map((c, i) => (
              <div key={i} className="operation-caller">
                <Field label="调用项目">
                  <select
                    required
                    value={c.projectId}
                    onChange={(e) => caller(i, { projectId: e.target.value, flowId: '' })}
                  >
                    <option value={project.id}>{project.name} · 本项目</option>
                    {catalog.data?.projects
                      .filter((p) => p.id !== project.id)
                      .map((p) => (
                        <option key={p.id} value={p.id}>
                          {p.name}
                        </option>
                      ))}
                  </select>
                </Field>
                <Field label="调用入口 ID">
                  <input
                    list={'call-flow-' + i}
                    required
                    value={c.flowId}
                    onChange={(e) => caller(i, { flowId: e.target.value })}
                    placeholder="开始节点 ID"
                  />
                  <datalist id={'call-flow-' + i}>
                    {catalog.data?.projects
                      .find((p) => p.id === c.projectId)
                      ?.flows.map((f) => (
                        <option key={f.id} value={f.id}>
                          {f.name}
                        </option>
                      ))}
                  </datalist>
                </Field>
                {spec.callers.length > 1 && (
                  <button
                    type="button"
                    className="text-button"
                    onClick={() => update({ callers: spec.callers.filter((_, n) => i !== n) })}
                  >
                    移除
                  </button>
                )}
              </div>
            ))}
            <button
              className="text-button"
              type="button"
              disabled={spec.callers.length >= 32}
              onClick={() => update({ callers: [...spec.callers, firstCaller()] })}
            >
              添加调用范围
            </button>
          </>
        )}
        {review && (
          <div className="operation-review">
            <strong>
              {spec.name} · v{version} · 修订 {review.operation.revision}
            </strong>
            <p>
              参数 ·{' '}
              {review.operation.parameters?.map((p) => p.key + ' (' + p.kind + ')').join('、') ||
                '无'}
              {review.operation.requiresScene ? ' · 必须选择场景' : ''}
            </p>
            <p>
              结果 ·{' '}
              {Object.entries(review.operation.outputs)
                .map(([key, t]) => key + ' (' + t + ')')
                .join('、') || '仅运行状态'}
            </p>
            <p>
              可见成员 {spec.userIds.length} 人 · 允许 {spec.callers.length} 个入口调用
            </p>
          </div>
        )}
      </Form>
    </Modal>
  );
}
