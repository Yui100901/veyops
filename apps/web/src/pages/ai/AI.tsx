import { InlineEditor, useInlineEditor } from '../../InlineEditor';
import { useEffect, useState } from 'react';
import type { FormEvent } from 'react';
import {
  ArrowDown,
  ArrowUp,
  Bot,
  Check,
  KeyRound,
  LoaderCircle,
  Pencil,
  PlugZap,
  Plus,
  ShieldCheck,
} from 'lucide-react';
import { api, ApiError, message, post, remove, useResource } from '../../api';
import {
  Confirm,
  DeleteIconButton,
  Empty,
  ErrorBanner,
  Field,
  Form,
  Loading,
  Section,
  Status,
} from '../../components';
import type { Project, Repository, Server, ServerGroup, ProjectDetail, User } from '../../models';
import { ActionRules, type ActionRule } from './AIControls';
import { GroupedTargetPicker } from '../operations/CompactTargetPicker';
import '../projects/settings/project-configuration.css';
import './provider-order.css';

interface AIProvider {
  id: string;
  name: string;
  baseUrl: string;
  model: string;
  credentialId?: string;
  timeoutSeconds: number;
  enabled: boolean;
  priority?: number;
  configured: boolean;
  createdAt: number;
}
export type AIMode = 'READ_ONLY' | 'CONFIRM' | 'FULL_CONTROL';
interface AIPolicy {
  mode: AIMode;
  projectId?: string;
  serverIds?: string[];
  projectIds?: string[];
  repositoryIds?: string[];
  approvedPipelineHashes?: string[];
  allowedActions?: string[];
  deniedActions?: string[];
  requireConfirmActions?: string[];
  actionRules?: ActionRule[];
}
interface Policies {
  systemConfigured: boolean;
  system: AIPolicy;
  projects: AIPolicy[];
}
export interface Proposal {
  id: string;
  scopeRevoked?: boolean;
  actionType: string;
  payload: Record<string, unknown>;
  preview: Record<string, unknown>;
  riskLevel: string;
  status: string;
  expiresAt: number;
  taskId?: string;
  createdAt: number;
  conversationId?: string | null;
}
export const modes: { value: AIMode; name: string; description: string }[] = [
  {
    value: 'READ_ONLY',
    name: '只读规划',
    description: '巡检、排查并生成流程草稿，由你决定采用或放弃。',
  },
  { value: 'CONFIRM', name: '逐步审批', description: '可查询和巡检。安装、部署等变更需逐项批准。' },
  {
    value: 'FULL_CONTROL',
    name: '完全控制',
    description: '在明确授权范围内安装预置组件、执行获准操作或打开 PR。PR 由人工合并。',
  },
];
export const actionLabels: Record<string, string> = {
  list_server_images: '查询服务器镜像',
  browse_image_registry: '浏览镜像仓库',
  manage_image: '管理 Docker 镜像',
  execute_command: '执行远程命令',
  inspect_servers: '只读服务器巡检',
  initialize_component: '初始化目标环境',
  run_execution_flow: '启动已发布执行流',
  publish_source_branch: '推送代码审查分支',
  open_pull_request: '创建 Pull Request',
};
const componentLabels: Record<string, string> = {
  docker: 'Docker',
  compose: 'Docker Compose',
  node: 'Node.js',
  nginx: 'Nginx',
};
export const riskLabels: Record<string, string> = {
  LOW: '低风险',
  MEDIUM: '中等风险',
  HIGH: '高风险',
  UNKNOWN: '未知风险，需核对全部操作',
};
export function AISettings({ user }: { user: User }) {
  const providers = useResource<AIProvider[]>('/ai/providers');
  const policies = useResource<Policies>('/ai/policies');
  const projects = useResource<Project[]>('/projects');
  const servers = useResource<Server[]>('/servers');
  const [editing, setEditing] = useInlineEditor<Partial<AIProvider>>();
  const [deleting, setDeleting] = useState<AIProvider>();
  const [policyProject, setPolicyProject] = useState('');
  const projectScope = useResource<ProjectDetail>(
    policyProject ? '/projects/' + policyProject : null,
  );
  const [pending, setPending] = useState('');
  const [error, setError] = useState('');
  const [notice, setNotice] = useState('');
  const admin = user.role === 'ADMIN';
  // Only the Go API advertises an order. Legacy Nest enables one connection at a time.
  const rows = providers.data ?? [];
  const ordered = rows.length > 0 && rows.every((p) => Number.isInteger(p.priority));
  const enabledIds = rows.filter((p) => p.enabled).map((p) => p.id);
  const nextPrimary = rows.find((p) => p.priority === 2);
  const deletionNote =
    deleting?.priority === 1
      ? nextPrimary
        ? `“${nextPrimary.name}”将成为主用连接。`
        : '删除后将没有可用的模型连接。'
      : '';
  const busy = !!pending || providers.loading || !!providers.error;
  function editProvider(provider: Partial<AIProvider>) {
    setError('');
    setNotice('');
    setEditing(provider);
  }
  async function runAction(action: string, run: () => Promise<void>) {
    if (!admin || busy) return;
    setPending(action);
    setError('');
    setNotice('');
    try {
      await run();
    } catch (err) {
      const conflict = err instanceof ApiError && err.status === 409;
      setError(
        action === 'order' && conflict
          ? '连接顺序已变化，本次调整未保存。请核对最新顺序后再试。'
          : message(err),
      );
      // Never replay an order change on top of someone else's edits.
      if (action === 'order' || conflict) await providers.reload();
    } finally {
      setPending('');
    }
  }
  function testProvider(p: AIProvider) {
    return runAction('test-' + p.id, async () => {
      const r = await post<{ success?: boolean; message?: string }>(`/ai/providers/${p.id}/test`);
      if (r.success === false) setError(r.message || `${p.name} 连接失败`);
      else setNotice(`${p.name} 连接成功` + (r.message ? ` · ${r.message}` : ''));
    });
  }
  // A null position disables the connection. Moving one item preserves the
  // relative order of every other enabled connection.
  function moveProvider(p: AIProvider, position: number | null) {
    if (!ordered) return;
    return runAction('order', async () => {
      const providerIds = enabledIds.filter((id) => id !== p.id);
      if (position !== null) providerIds.splice(position, 0, p.id);
      const updated = await api<AIProvider[]>('/ai/providers/order', {
        method: 'PUT',
        body: JSON.stringify({ providerIds, expectedOrder: enabledIds }),
      });
      providers.setData(updated);
      const primary = updated.find((row) => row.priority === 1);
      setNotice(
        primary ? `已更新连接顺序，当前主用连接为“${primary.name}”。` : '所有模型连接均已禁用。',
      );
    });
  }
  function toggle(p: AIProvider) {
    if (ordered) return moveProvider(p, p.enabled ? null : enabledIds.length);
    return runAction('toggle', async () => {
      await api(`/ai/providers/${p.id}`, {
        method: 'PATCH',
        body: JSON.stringify({ enabled: !p.enabled }),
      });
      await providers.reload();
    });
  }
  function deleteProvider() {
    if (!deleting) return;
    return runAction('delete', async () => {
      await remove(`/ai/providers/${deleting.id}`);
      setDeleting(undefined);
      await providers.reload();
    });
  }
  return (
    <div className="ai-settings" id="ai-settings">
      <div className="editor-origin" hidden={admin && Boolean(editing)}>
        <Section
          title="AI 模型连接"
          className="provider-settings"
          subtitle={
            ordered
              ? '只有已启用的连接会收到会话或诊断上下文。主用连接超时、限流或额度不足时，系统会按顺序自动切换到备用连接。'
              : rows.length
                ? '所有 AI 功能共用一个连接。启用其他连接会自动停用当前连接。'
                : '只有已启用的连接会收到会话或诊断上下文。'
          }
          action={
            admin && (
              <button
                className="button primary small"
                disabled={busy}
                onClick={() =>
                  editProvider({
                    enabled: !rows.some(({ enabled, configured }) => enabled || configured),
                  })
                }
              >
                <Plus size={15} />
                添加连接
              </button>
            )
          }
        >
          <div className="section-body">
            <ErrorBanner
              error={providers.error || error}
              retry={providers.error ? providers.reload : undefined}
            />
            {notice && !providers.error && (
              <div className="success-notice" role="status">
                <Check size={16} />
                {notice}
              </div>
            )}
            {providers.loading ? (
              <Loading />
            ) : providers.error ? null : !rows.length ? (
              <Empty
                icon={<PlugZap size={25} />}
                title="尚未配置 AI"
                description={
                  admin
                    ? '按需添加兼容服务的 Base URL、模型和 API Key。密钥将加密保存。'
                    : '请联系管理员配置兼容的模型服务，手工运维不受影响。'
                }
              />
            ) : (
              <div
                className={ordered ? 'provider-list provider-list-ordered' : 'provider-list'}
                aria-busy={!!pending}
              >
                {ordered && enabledIds.length === 0 && (
                  <p className="field-note">当前没有启用的连接。首个启用的连接将成为主用连接。</p>
                )}
                {rows.map((p) => {
                  const index = (p.priority ?? 0) - 1;
                  return (
                    <div className="provider-card" key={p.id}>
                      <div className="provider-main">
                        {ordered ? (
                          p.enabled ? (
                            <span
                              className={index === 0 ? 'provider-rank primary' : 'provider-rank'}
                            >
                              {index === 0 ? '主用' : `备用 ${index}`}
                            </span>
                          ) : (
                            <Status value="DISABLED" />
                          )
                        ) : (
                          <span className="resource-avatar">
                            <Bot size={22} />
                          </span>
                        )}
                        <div>
                          <strong>{p.name}</strong>
                          <small>
                            {p.model} · {p.baseUrl}
                          </small>
                        </div>
                        {!ordered && <Status value={p.enabled ? 'ACTIVE' : 'DISABLED'} />}
                      </div>
                      <div className="provider-card-meta">
                        <span>
                          <KeyRound size={13} />
                          {p.configured ? '已安全配置密钥' : '密钥不可用'}
                        </span>
                        <span>超时 {p.timeoutSeconds} 秒</span>
                      </div>
                      {admin && (
                        <div className="provider-actions">
                          {ordered && p.enabled && enabledIds.length > 1 && (
                            <ProviderMoves
                              provider={p}
                              index={index}
                              count={enabledIds.length}
                              busy={busy}
                              onMove={(position) => moveProvider(p, position)}
                            />
                          )}
                          <button
                            className="text-button"
                            disabled={busy || !p.configured}
                            onClick={() => testProvider(p)}
                          >
                            <PlugZap size={14} />
                            {pending === 'test-' + p.id ? '测试中…' : '测试连接'}
                          </button>
                          <button
                            className="text-button edit-action"
                            disabled={busy}
                            onClick={() => editProvider(p)}
                          >
                            <Pencil size={14} />
                            编辑
                          </button>
                          <button
                            className="text-button"
                            disabled={busy || (!p.enabled && !p.configured)}
                            onClick={() => toggle(p)}
                          >
                            {p.enabled ? '禁用' : '启用'}
                          </button>
                          <DeleteIconButton
                            className="provider-delete-action"
                            label={`删除 ${p.name}`}
                            disabled={busy}
                            onClick={() => {
                              setError('');
                              setNotice('');
                              setDeleting(p);
                            }}
                          />
                        </div>
                      )}
                    </div>
                  );
                })}
              </div>
            )}
            <p className="field-note">
              {admin && ordered && '测试仅访问所选连接，不会切换到备用连接或改变顺序。'}
              API Key 加密保存在凭据中心。
            </p>
          </div>
        </Section>
        <div className="ai-policy-scope">
          <Field label="AI 授权范围">
            <select
              value={policyProject}
              onChange={(event) => setPolicyProject(event.target.value)}
            >
              <option value="">系统</option>
              {projects.data?.map((project) => (
                <option key={project.id} value={project.id}>
                  {project.name}
                </option>
              ))}
            </select>
          </Field>
        </div>
        <PolicyEditor
          key={policyProject}
          user={user}
          projectId={policyProject || undefined}
          repositories={policyProject ? projectScope.data?.repositories : undefined}
          policies={policies.data}
          error={policies.error || projects.error || projectScope.error}
          projects={policyProject ? undefined : projects.data || []}
          servers={servers.data || []}
          onSaved={policies.reload}
        />
      </div>
      {admin && editing && (
        <ProviderEditor
          provider={editing}
          ordered={ordered}
          hasConnections={rows.length > 0}
          onClose={() => setEditing(undefined)}
          onSaved={async () => {
            await providers.reload();
            setEditing(undefined);
          }}
        />
      )}
      {admin && deleting && (
        <Confirm
          title="删除模型连接"
          description={`确认移除“${deleting.name}”的连接配置？${deletionNote}历史对话会保留。`}
          onClose={() => setDeleting(undefined)}
          onConfirm={deleteProvider}
          busy={pending === 'delete'}
          error={error}
          destructive
        />
      )}
    </div>
  );
}

function ProviderMoves({
  provider,
  index,
  count,
  busy,
  onMove,
}: {
  provider: AIProvider;
  index: number;
  count: number;
  busy: boolean;
  onMove: (position: number) => void;
}) {
  return (
    <div className="provider-moves" role="group" aria-label={`${provider.name} 的优先级`}>
      {index > 0 && (
        <button
          className="text-button"
          disabled={busy || !provider.configured}
          onClick={() => onMove(0)}
        >
          设为首选
        </button>
      )}
      <button
        className="button secondary icon-button"
        aria-label={`上移 ${provider.name}`}
        title="上移"
        disabled={busy || index === 0}
        onClick={() => onMove(index - 1)}
      >
        <ArrowUp size={16} aria-hidden="true" />
      </button>
      <button
        className="button secondary icon-button"
        aria-label={`下移 ${provider.name}`}
        title="下移"
        disabled={busy || index === count - 1}
        onClick={() => onMove(index + 1)}
      >
        <ArrowDown size={16} aria-hidden="true" />
      </button>
    </div>
  );
}

function ProviderEditor({
  provider,
  ordered,
  hasConnections,
  onClose,
  onSaved,
}: {
  provider: Partial<AIProvider>;
  ordered: boolean;
  hasConnections: boolean;
  onClose: () => void;
  onSaved: () => Promise<void>;
}) {
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  async function save(e: FormEvent<HTMLFormElement>) {
    e.preventDefault();
    const f = new FormData(e.currentTarget);
    const enabled = f.get('enabled') === 'on';
    setBusy(true);
    setError('');
    try {
      await api(`/ai/providers${provider.id ? `/${provider.id}` : ''}`, {
        method: provider.id ? 'PATCH' : 'POST',
        body: JSON.stringify({
          name: f.get('name'),
          baseUrl: f.get('baseUrl'),
          model: f.get('model'),
          apiKey: f.get('apiKey') || undefined,
          timeoutSeconds: Number(f.get('timeoutSeconds')),
          enabled: provider.id && enabled === provider.enabled ? undefined : enabled,
        }),
      });
      await onSaved();
    } catch (err) {
      setError(message(err));
    } finally {
      setBusy(false);
    }
  }
  return (
    <InlineEditor
      busy={busy}
      title={provider.id ? '编辑模型连接' : '添加模型连接'}
      description="请填写兼容 OpenAI 的服务地址与模型。启用前，请确认该服务可以接收会话和诊断上下文。"
      onClose={onClose}
    >
      <Form onSubmit={save} onCancel={onClose} error={error} busy={busy}>
        <Field label="名称" required>
          <input
            name="name"
            defaultValue={provider.name}
            required
            maxLength={100}
            autoFocus
            placeholder="例如 DeepSeek"
          />
        </Field>
        <Field
          label="Base URL"
          required
          hint="填写服务根地址或带 /v1 的地址，不含 /chat/completions。"
        >
          <input
            name="baseUrl"
            type="url"
            required
            defaultValue={provider.baseUrl}
            placeholder="https://api.deepseek.com"
          />
        </Field>
        <Field label="模型名称" required hint="以模型服务实际支持的名称为准。">
          <input name="model" required defaultValue={provider.model} placeholder="deepseek-flash" />
        </Field>
        <Field
          label={provider.id ? '更换 API Key（留空保留）' : 'API Key'}
          required={!provider.id}
          hint="密钥加密保存，不会回显。修改连接地址时，请核对密钥接收方。"
        >
          <input
            type="password"
            name="apiKey"
            required={!provider.id}
            autoComplete="new-password"
            placeholder={provider.id ? '已保存的密钥不会回显' : '输入 API Key'}
          />
        </Field>
        <Field label="请求超时（秒）">
          <input
            name="timeoutSeconds"
            type="number"
            min={5}
            max={180}
            defaultValue={provider.timeoutSeconds || 60}
            required
          />
        </Field>
        <label className="checkbox-row">
          <input name="enabled" type="checkbox" defaultChecked={provider.enabled ?? true} />
          启用此连接
          {ordered ? '（新启用的连接排在末尾）' : hasConnections && '（自动停用其他连接）'}
        </label>
      </Form>
    </InlineEditor>
  );
}
function policyIds(value: string) {
  return [
    ...new Set(
      value
        .trim()
        .split(/[\s,]+/)
        .filter(Boolean),
    ),
  ];
}

function ProjectPolicySummary({
  projectId,
  system,
  project,
  mode,
  servers,
  repositories,
}: {
  projectId: string;
  system: AIPolicy;
  project?: AIPolicy;
  mode?: AIMode;
  servers?: Server[];
  repositories?: Repository[];
}) {
  const scopes = project ? [system, project] : [system];
  const projectAllowed = scopes.every(
    ({ projectIds }) => !projectIds || projectIds.includes(projectId),
  );
  const serverAllowed = (id: string) =>
    scopes.every((scope) => !scope.serverIds || scope.serverIds.includes(id));
  const repositoryAllowed = (id: string) =>
    scopes.every((scope) => !scope.repositoryIds || scope.repositoryIds.includes(id));
  const expired = scopes.flatMap((scope, index) => {
    const source = index === 0 ? '系统策略' : '项目策略';
    const scopedServers = new Set([
      ...(scope.serverIds ?? []),
      ...(scope.actionRules ?? []).flatMap((rule) => (rule.serverId ? [rule.serverId] : [])),
    ]);
    return [
      ...[...scopedServers]
        .filter((id) => servers && !servers.some((server) => server.id === id))
        .map((id) => ({ source, label: '服务器已移除或停用', id })),
      ...[...new Set(scope.repositoryIds)]
        .filter((id) => repositories && !repositories.some((repository) => repository.id === id))
        .map((id) => ({ source, label: '当前项目无此仓库', id })),
    ];
  });
  const showResources = (
    items: { name: string }[] | undefined,
    unrestricted: boolean,
    all: string,
  ) => {
    if (!projectAllowed) return '无';
    if (!items) return '等待资源列表';
    if (!items.length) return '无';
    if (unrestricted) return all;
    return items.map((item) => item.name).join('、');
  };
  const denied = [...new Set(scopes.flatMap((scope) => scope.deniedActions ?? []))];
  const actionLimits = scopes.flatMap(({ allowedActions }) =>
    allowedActions ? [allowedActions] : [],
  );
  const allowed = [...new Set(actionLimits[0])].filter(
    (action) => !denied.includes(action) && actionLimits.every((limit) => limit.includes(action)),
  );
  const approvals = [...new Set(scopes.flatMap((scope) => scope.requireConfirmActions ?? []))];
  const conditionalRules = scopes.reduce(
    (count, scope) => count + (scope.actionRules?.length ?? 0),
    0,
  );

  return (
    <div className="project-policy-summary">
      <div className="project-policy-heading">
        <ShieldCheck size={19} aria-hidden="true" />
        <strong>{project ? '项目自定义策略' : '继承系统默认策略'}</strong>
      </div>
      <dl>
        <div>
          <dt>会话权限上限</dt>
          <dd>{modes.find((item) => item.value === mode)?.name ?? '由会话选择'}</dd>
        </div>
        <div>
          <dt>项目权限</dt>
          <dd>{projectAllowed ? '当前项目在授权范围内' : '当前项目超出授权范围'}</dd>
        </div>
        <div>
          <dt>服务器范围</dt>
          <dd>
            {showResources(
              servers?.filter(({ id }) => serverAllowed(id)),
              scopes.every((scope) => !scope.serverIds),
              '全部可用服务器',
            )}
          </dd>
        </div>
        <div>
          <dt>仓库范围</dt>
          <dd>
            {showResources(
              repositories?.filter(({ id }) => repositoryAllowed(id)),
              scopes.every((scope) => !scope.repositoryIds),
              '当前项目的全部仓库',
            )}
          </dd>
        </div>
        {denied.length > 0 && (
          <div>
            <dt>禁止的操作</dt>
            <dd>{denied.map((action) => actionLabels[action] ?? action).join('、')}</dd>
          </div>
        )}
        {actionLimits.length > 0 && (
          <div>
            <dt>策略允许的执行类别</dt>
            <dd>{allowed.map((action) => actionLabels[action] ?? action).join('、') || '无'}</dd>
          </div>
        )}
        {approvals.length > 0 && (
          <div>
            <dt>必须审批</dt>
            <dd>{approvals.map((action) => actionLabels[action] ?? action).join('、')}</dd>
          </div>
        )}
        {conditionalRules > 0 && (
          <div>
            <dt>条件规则</dt>
            <dd>{conditionalRules} 条规则按执行时的角色和目标生效</dd>
          </div>
        )}
      </dl>
      {expired.length > 0 && (
        <details
          className="advanced-options"
          open={expired.some(({ source }) => source === '项目策略') || undefined}
        >
          <summary>不可用于本项目的引用（{expired.length} 项）</summary>
          <ul>
            {expired.map(({ source, label, id }) => (
              <li key={`${source}:${label}:${id}`}>
                {source} · {label} <code>{id}</code>
              </li>
            ))}
          </ul>
        </details>
      )}
    </div>
  );
}

function PolicyResourceOptions({
  resources,
  selected,
  enabled,
  resourceLabel,
  onChange,
}: {
  resources: { id: string; name: string; host?: string }[];
  selected: string[];
  enabled: boolean;
  resourceLabel: string;
  onChange: (next: string[]) => void;
}) {
  const unavailable = [...new Set(selected)]
    .filter((id) => !resources.some((resource) => resource.id === id))
    .map((id) => ({ id, name: `不可用${resourceLabel}`, host: id }));
  return (
    <div className="scope-options">
      {resources.length || unavailable.length ? (
        [...resources, ...unavailable].map(({ id, name, host }) => (
          <label className="checkbox-row policy-resource-option" key={id}>
            <input
              type="checkbox"
              disabled={!enabled}
              checked={selected.includes(id)}
              onChange={(event) =>
                onChange(
                  event.target.checked ? [...selected, id] : selected.filter((item) => item !== id),
                )
              }
            />
            {name}
            {host && <small>{host}</small>}
          </label>
        ))
      ) : (
        <p className="muted">暂无可选{resourceLabel}</p>
      )}
    </div>
  );
}

function PolicyEditor({
  user,
  projectId,
  policies,
  error,
  projects,
  servers,
  repositories: projectRepositories,
  onSaved,
}: {
  user: User;
  projectId?: string;
  policies?: Policies;
  error?: string;
  projects?: Project[];
  servers?: Server[];
  repositories?: Repository[];
  onSaved: () => void;
}) {
  const [mode, setMode] = useState<AIMode>('CONFIRM');
  const [ids, setIds] = useState<string[]>([]);
  const [projectIds, setProjectIds] = useState<string[]>([]);
  const [restrictServers, setRestrictServers] = useState(false);
  const [restrictProjects, setRestrictProjects] = useState(false);
  const [repositories, setRepositories] = useState('');
  const [restrictRepositories, setRestrictRepositories] = useState(false);
  const [denied, setDenied] = useState('');
  const [allowed, setAllowed] = useState('');
  const [restrictActions, setRestrictActions] = useState(false);
  const [required, setRequired] = useState('');
  const [actionRules, setActionRules] = useState<ActionRule[]>([]);
  const [busy, setBusy] = useState(false);
  const [saveError, setSaveError] = useState('');
  const [saved, setSaved] = useState(false);
  const [restoring, setRestoring] = useState(false);
  const groups = useResource<ServerGroup[]>(servers ? '/server-groups' : null);
  const policy = projectId
    ? policies?.projects.find((p) => p.projectId === projectId)
    : policies?.system;
  const systemLimit = policies?.systemConfigured ? policies.system.mode : undefined;
  const projectLimit = projectId ? policy?.mode : undefined;
  const effectiveMode = modes.find(
    (m) => m.value === systemLimit || m.value === projectLimit,
  )?.value;
  useEffect(() => {
    const p = policy;
    setMode(p?.mode || policies?.system.mode || 'CONFIRM');
    setIds(p?.serverIds || []);
    setProjectIds(p?.projectIds || []);
    setRestrictServers(p?.serverIds !== undefined);
    setRestrictProjects(p?.projectIds !== undefined);
    setRepositories(p?.repositoryIds?.join('\n') || '');
    setRestrictRepositories(p?.repositoryIds !== undefined);
    setDenied(p?.deniedActions?.join(', ') || '');
    setAllowed(p?.allowedActions?.join(', ') || '');
    setRestrictActions(p?.allowedActions !== undefined);
    setRequired(p?.requireConfirmActions?.join(', ') || '');
    setActionRules(p?.actionRules ?? []);
    setSaved(false);
  }, [policies?.system.mode, policy]);
  async function save(e: FormEvent) {
    e.preventDefault();
    if (mode === 'FULL_CONTROL' && !ids.length) {
      setSaveError('完全控制模式必须明确选择服务器授权范围');
      return;
    }
    setBusy(true);
    setSaveError('');
    setSaved(false);
    try {
      await api('/ai/policies', {
        method: 'PATCH',
        body: JSON.stringify({
          mode,
          projectId,
          actionRules,
          approvedPipelineHashes: policy?.approvedPipelineHashes,
          serverIds: restrictServers || mode === 'FULL_CONTROL' ? ids : undefined,
          projectIds: restrictProjects ? projectIds : undefined,
          repositoryIds: restrictRepositories ? policyIds(repositories) : undefined,
          allowedActions: restrictActions
            ? allowed
                .split(',')
                .map((s) => s.trim())
                .filter(Boolean)
            : undefined,
          deniedActions: denied
            .split(',')
            .map((s) => s.trim())
            .filter(Boolean),
          requireConfirmActions: required
            .split(',')
            .map((s) => s.trim())
            .filter(Boolean),
        }),
      });
      await onSaved();
      setSaved(true);
    } catch (err) {
      setSaveError(message(err));
    } finally {
      setBusy(false);
    }
  }
  async function restoreDefaults() {
    if (!projectId || busy) return;
    setBusy(true);
    setSaveError('');
    setSaved(false);
    try {
      await remove(`/ai/policies/projects/${projectId}`);
      await onSaved();
      setRestoring(false);
    } catch (err) {
      setSaveError(message(err));
    } finally {
      setBusy(false);
    }
  }
  return (
    <Section
      title={projectId ? '项目授权限制' : '系统授权限制'}
      subtitle="每个会话可选择自己的权限。会话操作同时受账号角色、系统和涉及项目的授权限制。"
    >
      <form className="section-body" onSubmit={save}>
        <ErrorBanner error={error || saveError} />
        {!projectId && policies && (
          <p className="field-note">
            {systemLimit
              ? '当前系统会话权限上限为「' +
                modes.find((m) => m.value === systemLimit)?.name +
                '」。'
              : '尚未设置系统会话权限上限。保存后，下方选择将作为所有会话的上限。'}
          </p>
        )}
        {projectId && policies && (
          <ProjectPolicySummary
            projectId={projectId}
            system={policies.system}
            project={policy}
            mode={effectiveMode}
            servers={servers}
            repositories={projectRepositories}
          />
        )}
        <fieldset disabled={user.role !== 'ADMIN' || busy || !policies}>
          <div className="ai-mode-options">
            {modes.map((m) => (
              <label
                className={`ai-mode-option ${mode === m.value ? 'selected' : ''}`}
                key={m.value}
              >
                <input
                  type="radio"
                  name="mode"
                  value={m.value}
                  checked={mode === m.value}
                  onChange={() => setMode(m.value)}
                />
                <strong>{m.name}</strong>
                <small>{m.description}</small>
              </label>
            ))}
          </div>
          <div className="form-grid">
            <div>
              <h3 className="field-title">允许的服务器范围</h3>
              <label className="checkbox-row">
                <input
                  type="checkbox"
                  checked={restrictServers || mode === 'FULL_CONTROL'}
                  disabled={mode === 'FULL_CONTROL'}
                  onChange={(e) => setRestrictServers(e.target.checked)}
                />
                限定为选中的服务器
              </label>
              <GroupedTargetPicker
                servers={servers ?? []}
                groups={groups.data ?? []}
                selection={{ serverIds: ids }}
                fixedServers
                disabled={!servers || busy || (!restrictServers && mode !== 'FULL_CONTROL')}
                onChange={({ serverIds }) => setIds(serverIds ?? [])}
              />
              <ErrorBanner error={groups.error} retry={groups.reload} />
            </div>
            {projectId && projectRepositories && (
              <div>
                <h3 className="field-title">允许的仓库范围</h3>
                <label className="checkbox-row">
                  <input
                    type="checkbox"
                    checked={restrictRepositories}
                    onChange={(event) => setRestrictRepositories(event.target.checked)}
                  />
                  限定为选中的项目仓库
                </label>
                <PolicyResourceOptions
                  resources={projectRepositories}
                  selected={policyIds(repositories)}
                  enabled={restrictRepositories}
                  resourceLabel="仓库"
                  onChange={(next) => setRepositories(next.join('\n'))}
                />
              </div>
            )}
            {!projectId && projects && (
              <div>
                <h3 className="field-title">允许的项目范围</h3>
                <label className="checkbox-row">
                  <input
                    type="checkbox"
                    checked={restrictProjects}
                    onChange={(e) => setRestrictProjects(e.target.checked)}
                  />
                  限定为选中的项目
                </label>
                <div className="scope-options">
                  {projects.map((p) => (
                    <label className="checkbox-row" key={p.id}>
                      <input
                        type="checkbox"
                        disabled={!restrictProjects}
                        checked={projectIds.includes(p.id)}
                        onChange={(e) =>
                          setProjectIds(
                            e.target.checked
                              ? [...projectIds, p.id]
                              : projectIds.filter((id) => id !== p.id),
                          )
                        }
                      />
                      {p.name}
                    </label>
                  ))}
                  {!projects.length && <p className="muted">暂无项目。</p>}
                </div>
              </div>
            )}
          </div>
          <details className="advanced-options">
            <summary>操作规则</summary>
            <ActionRules
              rules={actionRules}
              onChange={setActionRules}
              servers={servers ?? []}
              groups={groups.data ?? []}
            />
            <label className="checkbox-row">
              <input
                type="checkbox"
                checked={restrictActions}
                onChange={(e) => setRestrictActions(e.target.checked)}
              />
              仅允许指定的执行类别
            </label>
            {restrictActions && (
              <Field label="允许的执行类别" hint="逗号分隔；启用限定但留空会拒绝所有执行。">
                <input
                  value={allowed}
                  onChange={(e) => setAllowed(e.target.value)}
                  placeholder="initialize_component, publish_source_branch, open_pull_request"
                />
              </Field>
            )}
            <Field label="禁止的操作类别" hint="使用逗号分隔类别名称。">
              <input
                value={denied}
                onChange={(e) => setDenied(e.target.value)}
                placeholder="例如 execute_command, open_pull_request"
              />
            </Field>
            <Field label="强制确认的操作类别" hint="系统级规则不会被项目策略覆盖。">
              <input
                value={required}
                onChange={(e) => setRequired(e.target.value)}
                placeholder="例如 execute_command"
              />
            </Field>
            {!projectRepositories && (
              <>
                <label className="checkbox-row">
                  <input
                    type="checkbox"
                    checked={restrictRepositories}
                    onChange={(e) => setRestrictRepositories(e.target.checked)}
                  />
                  限制 AI 仓库范围
                </label>
                {restrictRepositories && (
                  <Field label="授权仓库 ID" hint="支持换行或逗号分隔。">
                    <textarea
                      className="mono"
                      rows={3}
                      value={repositories}
                      onChange={(e) => setRepositories(e.target.value)}
                    />
                  </Field>
                )}
              </>
            )}
          </details>
        </fieldset>
        <p className="field-note">
          未限定范围时仍受用户角色与全局规则限制；开启限定但未选择资源会拒绝该类操作。完全控制必须明确授权服务器。
        </p>
        {user.role === 'ADMIN' && (
          <div className="inline-form-footer">
            {saved && (
              <span className="success-text">
                <Check size={15} />
                策略已保存
              </span>
            )}
            {projectId && policy && (
              <button
                className="button secondary"
                type="button"
                disabled={busy}
                onClick={() => {
                  setSaveError('');
                  setRestoring(true);
                }}
              >
                恢复继承
              </button>
            )}
            <button className="button primary" disabled={busy || !policies} type="submit">
              {busy ? <LoaderCircle className="spin" size={16} /> : <ShieldCheck size={16} />}
              保存权限策略
            </button>
          </div>
        )}
      </form>
      {restoring && (
        <Confirm
          title="恢复继承系统策略"
          description={`当前项目的覆盖配置将被清除。恢复后，会话权限上限为「${modes.find((item) => item.value === systemLimit)?.name ?? '由会话选择'}」。`}
          onClose={() => {
            if (!busy) setRestoring(false);
          }}
          onConfirm={restoreDefaults}
          label="确认恢复继承"
          busy={busy}
          error={saveError}
        />
      )}
    </Section>
  );
}

export function ProposalPreview({ proposal, servers }: { proposal: Proposal; servers: Server[] }) {
  if (proposal.scopeRevoked)
    return (
      <p className="field-note" role="status">
        授权范围已变化，须重新生成提案
      </p>
    );
  const preview = proposal.preview || proposal.payload;
  const graphNodes =
    proposal.actionType === 'run_execution_flow' && Array.isArray(preview.nodes)
      ? (preview.nodes as { nodeId: string; name: string }[])
      : [];
  const graphDeliveries =
    proposal.actionType === 'run_execution_flow' && Array.isArray(preview.deliveries)
      ? (preview.deliveries as { requireApproval?: boolean; requireCodeReview?: boolean }[])
      : [];
  const targets = Array.isArray(preview.targets)
    ? (preview.targets as { id?: string; name?: string; host?: string }[])
    : Array.isArray(preview.serverIds)
      ? (preview.serverIds as string[]).map((id) => {
          const server = servers.find((s) => s.id === id);
          return { id, name: server?.name, host: server?.host };
        })
      : [];
  return (
    <>
      {proposal.actionType === 'run_execution_flow' && (
        <div className="deployment-review">
          <span>执行流</span>
          <strong>
            {String(preview.flowName ?? '')} · v{String(preview.version ?? '')}
          </strong>
          <span>本次节点</span>
          <span>{graphNodes.map((node) => node.name).join('、')}</span>
          {graphDeliveries.some(
            (delivery) => delivery.requireApproval || delivery.requireCodeReview,
          ) && (
            <>
              <span>发布门禁</span>
              <span>
                {[
                  graphDeliveries.some((delivery) => delivery.requireCodeReview) && '代码审核',
                  graphDeliveries.some((delivery) => delivery.requireApproval) && '部署审批',
                ]
                  .filter(Boolean)
                  .join('、')}
              </span>
            </>
          )}
        </div>
      )}
      {!!targets.length && (
        <div className="scope-options">
          {targets.map((t, i) => (
            <p className="checkbox-row" key={t.id || i}>
              <ShieldCheck size={14} />
              <strong>{t.name || t.id}</strong>
              <small>{t.host}</small>
            </p>
          ))}
        </div>
      )}
      {proposal.actionType === 'manage_image' && (
        <div className="deployment-review">
          <span>操作</span>
          <strong>
            {
              { PULL: '拉取镜像', MIGRATE: '迁移镜像', DELETE: '删除镜像', EXPORT: '导出镜像' }[
                String(preview.operation)
              ]
            }
          </strong>
          <span>镜像</span>
          <code>{String(preview.reference)}</code>
          {Boolean(preview.sourceServerId) && (
            <>
              <span>来源服务器</span>
              <strong>
                {servers.find((s) => s.id === preview.sourceServerId)?.name ??
                  String(preview.sourceServerId)}
              </strong>
            </>
          )}
          {Boolean(preview.imageId) && (
            <>
              <span>镜像 ID</span>
              <code>{String(preview.imageId)}</code>
            </>
          )}
          {Boolean(preview.registry) && (
            <>
              <span>仓库</span>
              <strong>{String(preview.registry)}</strong>
            </>
          )}
          {Boolean(preview.destination) && (
            <>
              <span>导出位置</span>
              <code>{String(preview.directory ?? '从任务详情下载')}</code>
            </>
          )}
        </div>
      )}
      {typeof preview.command === 'string' && (
        <>
          <h3 className="field-title">即将执行的命令</h3>
          <pre className="code-preview">{preview.command}</pre>
        </>
      )}
      {proposal.actionType === 'initialize_component' && typeof preview.component === 'string' && (
        <>
          <div className="deployment-review">
            <span>组件</span>
            <strong>{componentLabels[preview.component] || preview.component}</strong>
            <span>内置方案版本</span>
            <strong>v{String(preview.version || '')}</strong>
          </div>
          {typeof preview.summary === 'string' && <p className="field-note">{preview.summary}</p>}
        </>
      )}
      {(proposal.actionType === 'publish_source_branch' ||
        proposal.actionType === 'open_pull_request') && (
        <div className="deployment-review">
          <span>标题</span>
          <strong>{String(preview.title || '')}</strong>
          <span>基线分支</span>
          <code>{String(preview.baseBranch || '')}</code>
          <span>固定基线提交</span>
          <code>{String(preview.baseCommit || '')}</code>
          {typeof preview.branch === 'string' && (
            <>
              <span>代码审查分支</span>
              <code>{preview.branch}</code>
            </>
          )}
          {Array.isArray(preview.files) && (
            <>
              <span>变更文件</span>
              <span>{preview.files.join('、')}</span>
            </>
          )}
        </div>
      )}
      {proposal.actionType === 'publish_source_branch' && Array.isArray(proposal.payload.files) && (
        <details className="advanced-options">
          <summary>审阅拟写入的文件</summary>
          {proposal.payload.files.map((file: { path: string; content: string }) => (
            <div key={file.path}>
              <h3 className="field-title">{file.path}</h3>
              <pre className="code-preview">{file.content}</pre>
            </div>
          ))}
        </details>
      )}
      <details
        className="advanced-options"
        open={!targets.length && typeof preview.command !== 'string'}
      >
        <summary>完整操作预览</summary>
        <pre className="code-preview proposal-preview">{JSON.stringify(preview, null, 2)}</pre>
      </details>
    </>
  );
}
