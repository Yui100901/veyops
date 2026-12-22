import { useState } from 'react';
import { api, message, post, useResource } from '../../api';
import { ErrorBanner, Field, Loading, Modal, Section } from '../../components';
import type { ProjectDetail, User } from '../../models';
import type { SceneRole } from '../execution-graph/execution-graph-definition';
import { SceneRoleEditor, SceneInstanceEditor, type SceneInstance } from './SceneEditor';
import './project-scenes.css';

type Spec = { roles: SceneRole[]; instances: SceneInstance[] };
type Data = Spec & { revision: number; revisions: Record<string, number> };
type Impact = {
  affected: string[];
  rolesChanged: boolean;
  impact: string;
  changed: boolean;
  entries: { id: string; version: number; name: string }[];
  eventRules: { id: string; name: string }[];
};
type Props = { project: ProjectDetail; user: User };

export default function ProjectScenes(props: Props) {
  const path = '/projects/' + props.project.id + '/workspace/scenes';
  const data = useResource<Data>(path);
  if (data.error) return <ErrorBanner error={data.error} retry={data.reload} />;
  if (!data.data) return <Loading />;
  return (
    <SceneDraft
      key={data.data.revision}
      {...props}
      path={path}
      source={data.data}
      reload={data.reload}
    />
  );
}
function SceneDraft({
  project,
  user,
  path,
  source,
  reload,
}: Props & { source: Data; path: string; reload: () => Promise<void> }) {
  const [draft, edit] = useState<Spec>({ roles: source.roles, instances: source.instances });
  const [role, setRole] = useState<SceneRole | 'new'>();
  const [instance, setInstance] = useState<SceneInstance | 'new'>();
  const [filter, search] = useState('');
  const [batch, setBatch] = useState<string>();
  const [busy, setBusy] = useState(false);
  const [error, showError] = useState('');
  const [review, setReview] = useState<{ spec: Spec; preview: Impact }>();
  const [page, jump] = useState(0);
  const visible = draft.instances.filter((i) =>
    (i.id + ' ' + i.name).toLowerCase().includes(filter.trim().toLowerCase()),
  );
  const current = Math.min(page, Math.max(0, Math.ceil(visible.length / 10) - 1));
  const dirty =
    JSON.stringify(draft) !== JSON.stringify({ roles: source.roles, instances: source.instances });
  function update(spec: Spec) {
    edit(spec);
    showError('');
    setReview(undefined);
  }
  async function preview() {
    setBusy(true);
    showError('');
    try {
      const spec = batch !== undefined ? (JSON.parse(batch) as Spec) : draft;
      const result = await post<Impact>(path + '/preview', {
        expectedRevision: source.revision,
        spec,
      });
      setBatch(undefined);
      setReview({ spec, preview: result });
    } catch (e) {
      showError(e instanceof SyntaxError ? '请检查 JSON 格式。' : message(e));
    } finally {
      setBusy(false);
    }
  }
  async function save() {
    if (!review) return;
    setBusy(true);
    showError('');
    try {
      await api(path, {
        method: 'PUT',
        body: JSON.stringify({
          expectedRevision: source.revision,
          spec: review.spec,
          expectedImpact: review.preview.impact,
        }),
      });
      await reload();
    } catch (e) {
      showError(message(e));
    } finally {
      setBusy(false);
    }
  }
  const changes = review?.preview;
  return (
    <div className="workbench-stack project-scenes">
      <Section
        title="场景配置"
        body="regular"
        subtitle={
          '修订 ' + source.revision + ' · 角色约定能力与数量，每个实例分别指定成员、资源和授权。'
        }
        action={
          <div className="workbench-actions">
            <button
              className="button secondary small"
              disabled={busy}
              onClick={() => {
                showError('');
                setBatch(JSON.stringify(draft, null, 2));
              }}
            >
              批量配置
            </button>
            <button className="button primary small" disabled={busy} onClick={() => void preview()}>
              预览影响
            </button>
          </div>
        }
      >
        {dirty ? (
          <div className="workbench-actions">
            <span role="status">当前草稿尚未保存</span>
            <button
              className="text-button"
              onClick={() => update({ roles: source.roles, instances: source.instances })}
            >
              放弃修改
            </button>
          </div>
        ) : (
          <span>
            配置已保存 · {source.roles.length} 个角色 · {source.instances.length} 个实例
          </span>
        )}
        {!review && batch === undefined && <ErrorBanner error={error} retry={reload} />}
      </Section>
      <Section
        title="资源角色"
        body="regular"
        action={
          <button className="button secondary small" onClick={() => setRole('new')}>
            添加角色
          </button>
        }
      >
        {draft.roles.length === 0 && (
          <p className="mini-empty">先定义场景所需的传感器、控制设备或发布环境。</p>
        )}
        {draft.roles.map((r) => (
          <div className="workspace-row" key={r.id}>
            <div>
              <strong>
                {r.name} · {r.id}
              </strong>
              <small>
                {r.kind === 'ENVIRONMENT'
                  ? '发布环境'
                  : r.capability?.id + ' v' + r.capability?.version}{' '}
                · 数量 {r.min}–{r.max}
              </small>
            </div>
            <span>{r.operations.join(' / ')}</span>
            <button className="text-button" onClick={() => setRole(r)}>
              编辑角色
            </button>
            <button
              className="text-button"
              onClick={() =>
                update({
                  roles: draft.roles.filter((v) => v.id !== r.id),
                  instances: draft.instances.map((i) => ({
                    ...i,
                    bindings: Object.fromEntries(
                      Object.entries(i.bindings).filter(([k]) => k !== r.id),
                    ),
                  })),
                })
              }
            >
              移除角色
            </button>
          </div>
        ))}
      </Section>
      <Section
        title="场景实例"
        body="regular"
        action={
          <button
            className="button secondary small"
            disabled={!draft.roles.length}
            onClick={() => setInstance('new')}
          >
            添加实例
          </button>
        }
      >
        <Field label="查找实例">
          <input
            placeholder="名称或实例标识"
            value={filter}
            onChange={(e) => {
              search(e.target.value);
              jump(0);
            }}
          />
        </Field>
        {!visible.length && (
          <p className="mini-empty">{filter ? '没有匹配的实例' : '尚未配置实例'}</p>
        )}
        {visible.slice(current * 10, current * 10 + 10).map((i) => (
          <div className="workspace-row" key={i.id}>
            <div>
              <strong>
                {i.name} · {i.id}
              </strong>
              <small>
                {i.userIds.length} 位成员 ·{' '}
                {source.revisions[i.id] ? '修订 ' + source.revisions[i.id] : '待新增'}
              </small>
              <details>
                <summary>查看角色绑定 ({Object.keys(i.bindings).length})</summary>
                {draft.roles.map((r) => {
                  const b = i.bindings[r.id];
                  return (
                    <p key={r.id}>
                      {r.name} · {b?.nodeId ?? b?.groupId ?? b?.environmentId ?? '未绑定'}
                      {b?.serverId && ' / ' + b.serverId}
                    </p>
                  );
                })}
              </details>
            </div>
            <button className="text-button" onClick={() => setInstance(i)}>
              编辑实例
            </button>
            <button
              className="text-button"
              onClick={() =>
                update({ ...draft, instances: draft.instances.filter((v) => v.id !== i.id) })
              }
            >
              解除绑定
            </button>
          </div>
        ))}
        {visible.length > 10 && (
          <div className="workbench-actions">
            <button
              className="button secondary small"
              disabled={!current}
              onClick={() => jump(current - 1)}
            >
              上一页
            </button>
            {current + 1} / {Math.ceil(visible.length / 10)}
            <button
              className="button secondary small"
              disabled={(current + 1) * 10 >= visible.length}
              onClick={() => jump(current + 1)}
            >
              下一页
            </button>
          </div>
        )}
      </Section>
      {role && (
        <SceneRoleEditor
          initial={role === 'new' ? undefined : role}
          project={project}
          onClose={() => setRole(undefined)}
          save={(r) => {
            update({
              ...draft,
              roles:
                role === 'new'
                  ? [...draft.roles, r]
                  : draft.roles.map((v) => (v.id === r.id ? r : v)),
            });
            setRole(undefined);
          }}
        />
      )}
      {instance && (
        <SceneInstanceEditor
          project={project}
          actor={user.id}
          roles={draft.roles}
          initial={instance === 'new' ? undefined : instance}
          onClose={() => setInstance(undefined)}
          save={(i) => {
            update({
              ...draft,
              instances:
                instance === 'new'
                  ? [...draft.instances, i]
                  : draft.instances.map((v) => (v.id === i.id ? i : v)),
            });
            setInstance(undefined);
          }}
        />
      )}
      {batch !== undefined && (
        <Modal
          wide
          title="批量配置场景"
          description="按完整清单替换。未包含的实例将解除绑定，引用和底层设备保留。先核对变更，再确认保存。"
          onClose={() => {
            setBatch(undefined);
            showError('');
          }}
          busy={busy}
        >
          <div className="form-body">
            <Field label="角色与实例 JSON">
              <textarea
                rows={16}
                className="mono"
                value={batch}
                onChange={(e) => setBatch(e.target.value)}
              />
            </Field>
            <ErrorBanner error={error} />
            <button className="button primary" disabled={busy} onClick={() => void preview()}>
              预览批量影响
            </button>
          </div>
        </Modal>
      )}
      {review && changes && (
        <Modal
          wide
          title="场景变更预览"
          onClose={() => {
            setReview(undefined);
            showError('');
            edit(review.spec);
          }}
          busy={busy}
        >
          <div className="form-body">
            <strong>
              {changes.rolesChanged ? '角色要求有变化 · ' : ''}影响 {changes.affected.length} 个实例
            </strong>
            <p>
              旧预览将失效。运行中尚未派发的步骤不会改派到新目标。受影响的事件来源需重新预检规则。
            </p>
            {changes.affected.map((id) => (
              <details key={id} className="scene-diff">
                <summary>
                  {id} · {review.spec.instances.find((i) => i.id === id)?.name ?? '解除绑定'}
                </summary>
                <div className="scene-grid">
                  {[source, review.spec].map((s, index) => (
                    <div key={index}>
                      {index ? '调整后' : '原配置'}
                      <pre>
                        {JSON.stringify(s.instances.find((i) => i.id === id) ?? '无绑定', null, 2)}
                      </pre>
                    </div>
                  ))}
                </div>
              </details>
            ))}
            <strong>关联入口和自动规则</strong>
            {!changes.entries.length && !changes.eventRules.length && <p>无关联发布入口或规则</p>}
            {changes.entries.map((e) => (
              <p key={e.id + '-' + e.version}>
                {e.name} · v{e.version}
              </p>
            ))}
            {changes.eventRules.map((e) => (
              <p key={e.id}>{e.name}</p>
            ))}
            <ErrorBanner error={error} />
            <button
              className="button primary"
              disabled={busy || !changes.changed}
              onClick={() => void save()}
            >
              {changes.changed ? '确认保存场景' : '没有变更'}
            </button>
          </div>
        </Modal>
      )}
    </div>
  );
}
