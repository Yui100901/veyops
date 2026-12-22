import { SourceDialog } from './SourceDialog';
import { useState } from 'react';
import { Plus } from 'lucide-react';
import { api, message, remove, useResource } from '../../api';
import {
  Confirm,
  ErrorBanner,
  Field,
  Form,
  Loading,
  Modal,
  RefreshButton,
  Section,
} from '../../components';
import type { ManagedUser } from '../../models';
import { resourceName } from './resource-access';
import { ProtectionDialog } from './ProtectionDialog';
import type { Protection } from './ProtectionDialog';
import type {
  ReleaseEnvironment,
  Resource,
  ResourceCatalog,
  ResourceScope,
} from './resource-access';

function toggle(ids: string[], id: string) {
  return ids.includes(id) ? ids.filter((value) => value !== id) : [...ids, id];
}

function keep(ids: string[], rows: Resource[]) {
  const valid = new Set(rows.map((row) => row.id));
  return ids.filter((id) => valid.has(id));
}

function Choices({
  title,
  items,
  selected,
  onChange,
  empty,
  extra,
}: {
  title: string;
  items: Resource[];
  selected: string[];
  onChange: (ids: string[]) => void;
  empty: string;
  extra?: { label: string; selected: string[]; onChange: (ids: string[]) => void };
}) {
  return (
    <fieldset className="access-choices">
      <legend>
        {title} · {selected.length}/{items.length}
      </legend>
      {items.length === 0 ? (
        <small>{empty}</small>
      ) : (
        <div>
          {items.map((item) => (
            <div className="access-grant-row" key={item.id}>
              <label>
                <input
                  type="checkbox"
                  checked={selected.includes(item.id)}
                  onChange={() => onChange(toggle(selected, item.id))}
                />
                {item.name}
              </label>
              {extra && (
                <label>
                  <input
                    type="checkbox"
                    aria-label={item.name + ' · ' + extra.label}
                    disabled={!selected.includes(item.id)}
                    checked={extra.selected.includes(item.id)}
                    onChange={() => extra.onChange(toggle(extra.selected, item.id))}
                  />
                  {extra.label}
                </label>
              )}
            </div>
          ))}
        </div>
      )}
    </fieldset>
  );
}

type ScopeProps = { account: ManagedUser; onClose: () => void; onSaved: () => void };

export function ScopeDialog(props: ScopeProps) {
  const catalog = useResource<ResourceCatalog>('/access/catalog');
  const scope = useResource<ResourceScope>(`/users/${props.account.id}/access`);
  const [busy, setBusy] = useState(false);
  return (
    <Modal
      wide
      title={props.account.username + ' · 资源权限'}
      description="保存将撤销该用户的现有会话。指定范围仅开放授权工作台。"
      busy={busy}
      onClose={props.onClose}
    >
      {catalog.data && scope.data ? (
        <ScopeEditor
          {...props}
          initial={scope.data}
          catalog={catalog.data}
          busy={busy}
          setBusy={setBusy}
        />
      ) : (
        <div className="form-body">
          {catalog.loading || scope.loading ? (
            <Loading />
          ) : (
            <ErrorBanner
              error={catalog.error || scope.error}
              retry={() => {
                void catalog.reload();
                void scope.reload();
              }}
            />
          )}
        </div>
      )}
    </Modal>
  );
}

function eligibleEnvironments(catalog: ResourceCatalog, scope: ResourceScope) {
  return catalog.environments.filter(
    (env) =>
      scope.projectIds.includes(env.projectId) &&
      env.serverIds.some((id) => scope.serverIds.includes(id)),
  );
}

function normalizeScope(scope: ResourceScope, catalog: ResourceCatalog, operator: boolean) {
  const projectIds = keep(scope.projectIds, catalog.projects);
  const serverIds = keep(scope.serverIds, catalog.servers);
  const possible = eligibleEnvironments(catalog, { ...scope, projectIds, serverIds });
  const environmentIds = keep(scope.environmentIds, possible);
  return {
    ...scope,
    projectIds,
    serverIds,
    environmentIds,
    commandServerIds: operator ? scope.commandServerIds.filter((id) => serverIds.includes(id)) : [],
    historyEnvironmentIds: (scope.historyEnvironmentIds ?? []).filter((id) =>
      environmentIds.includes(id),
    ),
    runEnvironmentIds: operator
      ? scope.runEnvironmentIds.filter((id) => environmentIds.includes(id))
      : [],
  };
}

function ScopeEditor({
  account,
  onClose,
  onSaved,
  initial,
  catalog,
  busy,
  setBusy,
}: ScopeProps & {
  initial: ResourceScope;
  catalog: ResourceCatalog;
  busy: boolean;
  setBusy: (value: boolean) => void;
}) {
  const operator = account.role === 'OPERATOR';
  const [scope, setScope] = useState(() => normalizeScope(initial, catalog, operator));
  const [error, setError] = useState('');
  function change(next: Partial<ResourceScope>) {
    setScope(normalizeScope({ ...scope, ...next }, catalog, operator));
  }
  const environments = eligibleEnvironments(catalog, scope).map((env) => ({
    ...env,
    name: resourceName(catalog.projects, env.projectId) + ' / ' + env.name,
  }));
  async function save() {
    if (busy) return;
    setBusy(true);
    setError('');
    try {
      await api(`/users/${account.id}/access`, {
        method: 'PUT',
        body: JSON.stringify(
          scope.restricted ? scope : { restricted: false, revision: initial.revision },
        ),
      });
      onSaved();
    } catch (err) {
      setError(message(err));
    } finally {
      setBusy(false);
    }
  }
  return (
    <Form
      onSubmit={(event) => {
        event.preventDefault();
        void save();
      }}
      onCancel={onClose}
      busy={busy}
      error={error}
      submit="保存权限"
    >
      <Field label="授权方式">
        <select
          value={scope.restricted ? 'restricted' : 'global'}
          onChange={(e) => change({ restricted: e.target.value === 'restricted' })}
        >
          <option value="restricted">指定范围</option>
          <option value="global">全局范围</option>
        </select>
      </Field>
      {!scope.restricted ? (
        <>
          <p>用户可以访问其角色允许的全部资源，之后添加的资源也会包含在内。</p>
          {initial.restricted && (
            <label className="checkbox-row">
              <input required type="checkbox" />
              我确认移除该用户的资源范围限制
            </label>
          )}
        </>
      ) : (
        <>
          <small>
            保留空白将不授予任何资源。移除项目或服务器会一并取消不再满足条件的环境权限。
          </small>
          <Choices
            title="可见项目"
            items={catalog.projects}
            selected={scope.projectIds}
            onChange={(projectIds) => change({ projectIds })}
            empty="暂无可用项目"
          />
          <Choices
            title="可见服务器"
            items={catalog.servers}
            selected={scope.serverIds}
            onChange={(serverIds) => change({ serverIds })}
            empty="暂无可用服务器"
            extra={
              operator
                ? {
                    label: '允许临时命令',
                    selected: scope.commandServerIds,
                    onChange: (commandServerIds) => change({ commandServerIds }),
                  }
                : undefined
            }
          />
          {operator && (
            <small>
              临时命令允许直接在目标服务器上执行自定义脚本。只需要运行发布入口时，请勿勾选。
            </small>
          )}
          <Choices
            title="可见发布环境"
            items={environments}
            selected={scope.environmentIds}
            onChange={(environmentIds) => change({ environmentIds })}
            empty="请先建立发布环境，再选择对应项目及至少一台关联服务器。"
            extra={
              operator
                ? {
                    label: '允许运行',
                    selected: scope.runEnvironmentIds,
                    onChange: (runEnvironmentIds) => change({ runEnvironmentIds }),
                  }
                : undefined
            }
          />
          <Choices
            title="查看团队运行记录"
            items={environments.filter((e) => scope.environmentIds.includes(e.id))}
            selected={scope.historyEnvironmentIds ?? []}
            onChange={(historyEnvironmentIds) => change({ historyEnvironmentIds })}
            empty="请先勾选可见发布环境。"
          />
          <small>
            只读交接包括选定环境下已授权目标和入口的历史、自动构建结果与安全摘要。不能因此运行、编辑、重试或访问原始日志。
          </small>
        </>
      )}
    </Form>
  );
}

export function EnvironmentManager() {
  const protections = useResource<{ items: Protection[] }>('/access/protections');
  const [sources, setSources] = useState<ReleaseEnvironment>();
  const [protecting, setProtecting] = useState<ReleaseEnvironment>();
  const catalog = useResource<ResourceCatalog>('/access/catalog');
  const [editing, setEditing] = useState<ReleaseEnvironment | 'new'>();
  const [deleting, setDeleting] = useState<ReleaseEnvironment>();
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  const data = catalog.data;
  function reload() {
    void catalog.reload();
    void protections.reload();
  }
  async function erase() {
    if (!deleting || busy) return;
    setBusy(true);
    try {
      await remove(
        `/access/environments/${deleting.id}?revision=${encodeURIComponent(deleting.revision)}`,
      );
      setDeleting(undefined);
      await catalog.reload();
    } catch (err) {
      setError(message(err));
    } finally {
      setBusy(false);
    }
  }
  return (
    <Section
      title="发布环境"
      subtitle="将一个项目的已发布入口与服务器关联，再为用户分配环境。变量集合单独管理。"
      action={
        <div className="heading-actions">
          <RefreshButton onClick={reload} />
          <button className="button secondary" disabled={!data} onClick={() => setEditing('new')}>
            <Plus size={16} />
            新建环境
          </button>
        </div>
      }
    >
      <ErrorBanner error={catalog.error || protections.error} retry={reload} />
      {catalog.loading && <Loading />}
      {data &&
        (data.environments.length === 0 ? (
          <p>尚未配置发布环境。</p>
        ) : (
          <div className="table-scroll">
            <table>
              <thead>
                <tr>
                  <th>环境</th>
                  <th>项目</th>
                  <th>已发布入口</th>
                  <th>服务器</th>
                  <th>操作</th>
                </tr>
              </thead>
              <tbody>
                {data.environments.map((env) => {
                  const project = data.projects.find((p) => p.id === env.projectId);
                  const protectedEnv = protections.data?.items?.find(
                    (item) => item.environmentId === env.id,
                  );
                  const unavailable = !protections.data?.items || !!protections.error;
                  return (
                    <tr key={env.id}>
                      <td>
                        {env.name}
                        {protectedEnv && (
                          <small className="cell-sub">
                            已保护 · 已指定 {protectedEnv.approverIds.length} 名审批人
                            {!!protectedEnv.blockedServerIds?.length && (
                              <span role="alert" className="cell-sub">
                                无人可审 ·{' '}
                                {protectedEnv.blockedServerIds
                                  .map((id) => resourceName(data.servers, id))
                                  .join('、')}
                                ，请更新发布保护。
                              </span>
                            )}
                          </small>
                        )}
                      </td>
                      <td>{project?.name ?? '已不可用'}</td>
                      <td>
                        {env.flowIds.map((id) => resourceName(project?.flows ?? [], id)).join('、')}
                      </td>
                      <td>
                        {env.serverIds.map((id) => resourceName(data.servers, id)).join('、')}
                      </td>
                      <td>
                        <div className="row-actions">
                          <button className="text-button" onClick={() => setSources(env)}>
                            产物来源
                          </button>
                          <button
                            className="text-button"
                            disabled={unavailable}
                            onClick={() => setProtecting(env)}
                          >
                            发布保护
                          </button>
                          <button
                            className="text-button"
                            disabled={unavailable || !!protectedEnv}
                            onClick={() => setEditing(env)}
                          >
                            编辑
                          </button>
                          <button
                            className="text-button danger-text"
                            disabled={unavailable || !!protectedEnv}
                            onClick={() => {
                              setError('');
                              setDeleting(env);
                            }}
                          >
                            删除
                          </button>
                        </div>
                      </td>
                    </tr>
                  );
                })}
              </tbody>
            </table>
          </div>
        ))}
      {data && sources && (
        <SourceDialog env={sources} catalog={data} onClose={() => setSources(undefined)} />
      )}
      {data && protecting && (
        <ProtectionDialog
          env={protecting}
          projectName={resourceName(data.projects, protecting.projectId)}
          initial={protections.data?.items?.find((item) => item.environmentId === protecting.id)}
          onClose={() => setProtecting(undefined)}
          onSaved={() => {
            setProtecting(undefined);
            reload();
          }}
        />
      )}
      {data && editing && (
        <EnvironmentDialog
          catalog={data}
          initial={editing === 'new' ? undefined : editing}
          onClose={() => setEditing(undefined)}
          onSaved={() => {
            setEditing(undefined);
            void catalog.reload();
          }}
        />
      )}
      {deleting && (
        <Confirm
          title="删除发布环境"
          description={`删除「${deleting.name}」后成员将无法再通过此环境运行发布入口。项目、执行图与服务器会保留。`}
          destructive
          label="确认删除"
          busy={busy}
          error={error}
          onClose={() => setDeleting(undefined)}
          onConfirm={() => void erase()}
        />
      )}
    </Section>
  );
}

function EnvironmentDialog({
  catalog,
  initial,
  onClose,
  onSaved,
}: {
  catalog: ResourceCatalog;
  initial?: ReleaseEnvironment;
  onClose: () => void;
  onSaved: () => void;
}) {
  const [name, setName] = useState(initial?.name ?? '');
  const [projectId, setProjectId] = useState(initial?.projectId ?? '');
  const flows = catalog.projects.find((p) => p.id === projectId)?.flows ?? [];
  const [flowIds, setFlows] = useState(() => keep(initial?.flowIds ?? [], flows));
  const [serverIds, setServers] = useState(() => keep(initial?.serverIds ?? [], catalog.servers));
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  async function save() {
    if (busy) return;
    setBusy(true);
    try {
      await api('/access/environments', {
        method: 'PUT',
        body: JSON.stringify({
          id: initial?.id,
          revision: initial?.revision,
          name: name.trim(),
          projectId,
          flowIds,
          serverIds,
        }),
      });
      onSaved();
    } catch (err) {
      setError(message(err));
    } finally {
      setBusy(false);
    }
  }
  return (
    <Modal
      wide
      title={initial ? '编辑发布环境' : '新建发布环境'}
      description={
        initial
          ? '若已有成员获授权，新增入口或服务器前须先解除该环境的授权，或另建环境。'
          : '请选择至少一个已发布入口和一台服务器，创建后再向成员分配权限。'
      }
      busy={busy}
      onClose={onClose}
    >
      <Form
        onSubmit={(event) => {
          event.preventDefault();
          void save();
        }}
        onCancel={onClose}
        busy={busy}
        error={error}
        submit="保存环境"
        submitDisabled={!name.trim() || !projectId || !flowIds.length || !serverIds.length}
      >
        <Field label="环境名称">
          <input
            required
            maxLength={80}
            value={name}
            onChange={(event) => setName(event.target.value)}
            placeholder="例如，预发布"
          />
        </Field>
        <Field label="所属项目">
          <select
            required
            disabled={!!initial}
            value={projectId}
            onChange={(e) => {
              setProjectId(e.target.value);
              setFlows([]);
            }}
          >
            <option value="">选择项目</option>
            {catalog.projects.map((p) => (
              <option value={p.id} key={p.id}>
                {p.name}
              </option>
            ))}
          </select>
        </Field>
        <Choices
          title="已发布入口"
          items={flows.map((f) => ({ ...f, name: `${f.name} · v${f.version}` }))}
          selected={flowIds}
          onChange={setFlows}
          empty={projectId ? '该项目还没有可用入口，请先发布执行图。' : '请先选择项目。'}
        />
        <Choices
          title="可用服务器"
          items={catalog.servers}
          selected={serverIds}
          onChange={setServers}
          empty="请先登记并启用服务器。"
        />
      </Form>
    </Modal>
  );
}
