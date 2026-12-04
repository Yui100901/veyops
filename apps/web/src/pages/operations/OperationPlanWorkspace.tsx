import { useId, useState, type FormEvent } from 'react';
import { ArrowLeft, CirclePlay, Pencil, Plus, Workflow } from 'lucide-react';
import { api, formatTime, message, navigate, post, remove, useResource } from '../../api';
import {
  Confirm,
  DeleteIconButton,
  Empty,
  ErrorBanner,
  Field,
  Loading,
  Section,
} from '../../components';
import type { OperationParameter, Plan, Project, ProjectDetail, User } from '../../models';
import { ResourceCreateLink } from '../../ResourceCreateLink';
import { projectCreationPath } from '../projects/project-workspace-route';
import { GraphResourceContext } from '../execution-graph/graph-resource-context';
import type { GraphCanvas } from '../execution-graph/execution-graph-definition';
import { ProjectGraphEditor } from '../execution-graph/editor/ExecutionGraphEditor';
import { makeNode } from '../execution-graph/editor/graph-presets';
import { simplifiedModel } from '../execution-graph/simplified-flow';
import '../execution-graph/execution-graph.css';
import './operation-plan-workspace.css';

type PlanGraph = { canvas: GraphCanvas; projectId?: string; entryStartId?: string };
type CanvasPlan = Plan & PlanGraph & { legacyParameters?: OperationParameter[] };
type PlanVersion = {
  id: string;
  version: number;
  createdAt: number;
  name?: string;
  description?: string;
  osRequirements?: string;
  parameters?: OperationParameter[];
} & PlanGraph;
type PlanInput = {
  name: string;
  description: string;
  category: string;
  osRequirements: string;
  legacyParameters?: OperationParameter[];
} & PlanGraph;
function starterPlan(): PlanInput {
  const start = makeNode('START', simplifiedModel);
  const command = makeNode('SHELL', simplifiedModel);
  const end = makeNode('END', simplifiedModel);
  return {
    name: '',
    description: '',
    category: 'CUSTOM',
    osRequirements: '',
    entryStartId: start.id,
    canvas: {
      model: simplifiedModel,
      nodes: [
        { ...start, position: { x: 30, y: 60 } },
        { ...command, position: { x: 270, y: 60 } },
        { ...end, position: { x: 510, y: 60 }, finish: { workspaceRetention: 'KEEP_ON_FAILURE' } },
      ],
      edges: [
        { from: start.id, to: command.id },
        { from: command.id, to: end.id },
      ],
      endpoints: [{ startId: start.id, endId: end.id }],
      templates: [],
    },
  };
}

function PlanExecutionEditor({
  plan,
  name,
  role,
  onChange,
}: {
  plan: PlanGraph;
  name: string;
  role?: User['role'];
  onChange?: (next: GraphCanvas | ((latest: GraphCanvas) => GraphCanvas)) => void;
}) {
  const { projectId, canvas, entryStartId } = plan;
  const project = useResource<ProjectDetail>(
    projectId ? `/projects/${encodeURIComponent(projectId)}` : null,
  );
  const current = project.data?.id === projectId ? project.data : undefined;
  const editorProject: ProjectDetail = current ?? {
    id: '',
    name,
    slug: '',
    description: '',
    tags: [],
    status: 'ACTIVE',
    createdAt: 0,
    serviceCount: 0,
    environmentCount: 0,
    services: [],
    repositories: [],
    environments: [],
  };
  if (projectId && !current && project.loading) return <Loading />;
  return (
    <div className="operation-graph-workspace">
      <ErrorBanner error={project.error} retry={project.reload} />
      <GraphResourceContext.Provider
        value={
          current && !current.archived && onChange && role
            ? { role, reload: project.reload }
            : undefined
        }
      >
        <ProjectGraphEditor
          context="operation-plan"
          canvas={canvas}
          project={editorProject}
          canEdit={Boolean(onChange)}
          initialFlowId={entryStartId}
          onChange={onChange ?? (() => {})}
        />
      </GraphResourceContext.Provider>
    </div>
  );
}

function PlanEditor({
  initial,
  role,
  id,
  onClose,
  onSaved,
}: {
  initial: PlanInput;
  role: User['role'];
  id?: string;
  onClose: () => void;
  onSaved: () => void;
}) {
  const [plan, setPlan] = useState(initial);
  const [error, setError] = useState('');
  const [busy, setBusy] = useState(false);
  const formId = useId();
  const projects = useResource<Project[]>('/projects');
  const entries = plan.canvas.endpoints;
  const entryStartId =
    entries.find(({ startId }) => startId === plan.entryStartId)?.startId ?? entries[0]?.startId;
  async function save(event: FormEvent) {
    event.preventDefault();
    setError('');
    setBusy(true);
    const { legacyParameters, ...definition } = plan;
    const payload = {
      ...definition,
      name: plan.name.trim(),
      entryStartId,
      ...(legacyParameters?.length && { parameters: legacyParameters }),
    };
    try {
      if (id)
        await api(`/operation-plans/${id}`, { method: 'PATCH', body: JSON.stringify(payload) });
      else await post('/operation-plans', payload);
      onSaved();
    } catch (caught) {
      setError(message(caught));
    } finally {
      setBusy(false);
    }
  }
  return (
    <Section
      title={id ? '编辑运维方案' : '新建运维方案'}
      body="compact"
      action={
        <button type="button" className="button compact" onClick={onClose}>
          <ArrowLeft size={16} />
          返回方案列表
        </button>
      }
    >
      <div className="operation-plan-form">
        <form id={formId} className="operation-plan-form-fields" onSubmit={save}>
          <div className="operation-plan-fields">
            <Field label="方案名称">
              <input
                value={plan.name}
                onChange={(event) => setPlan({ ...plan, name: event.target.value })}
                required
                maxLength={120}
              />
            </Field>
            <Field label="适用系统">
              <input
                value={plan.osRequirements}
                onChange={(event) => setPlan({ ...plan, osRequirements: event.target.value })}
                maxLength={200}
              />
            </Field>
            <div className="operation-resource-field">
              <Field label="关联项目" hint="需要使用项目仓库、服务或产物时选择。">
                <select
                  value={plan.projectId ?? ''}
                  onChange={(event) =>
                    setPlan({ ...plan, projectId: event.target.value || undefined })
                  }
                >
                  <option value="">不关联项目</option>
                  {plan.projectId && !projects.data?.some(({ id }) => id === plan.projectId) && (
                    <option value={plan.projectId}>选中的项目</option>
                  )}
                  {projects.data?.map(({ id, name }) => (
                    <option key={id} value={id}>
                      {name}
                    </option>
                  ))}
                </select>
              </Field>
              {!busy && (
                <ResourceCreateLink href={'#' + projectCreationPath} onReturn={projects.reload}>
                  新建项目
                </ResourceCreateLink>
              )}
            </div>
            {entries.length > 1 && (
              <Field label="方案执行入口">
                <select
                  value={entryStartId}
                  onChange={(event) => setPlan({ ...plan, entryStartId: event.target.value })}
                >
                  {entries.map(({ startId }) => (
                    <option key={startId} value={startId}>
                      {plan.canvas.nodes.find(({ id }) => id === startId)?.name ?? startId}
                    </option>
                  ))}
                </select>
              </Field>
            )}
          </div>
          <ErrorBanner error={projects.error} retry={projects.reload} />
          <Field label="说明">
            <textarea
              rows={2}
              value={plan.description}
              onChange={(event) => setPlan({ ...plan, description: event.target.value })}
              maxLength={2000}
            />
          </Field>
        </form>
        <PlanExecutionEditor
          role={role}
          plan={{ ...plan, entryStartId }}
          name={plan.name || '运维方案'}
          onChange={
            busy
              ? undefined
              : (next) =>
                  setPlan((previous) => ({
                    ...previous,
                    canvas: typeof next === 'function' ? next(previous.canvas) : next,
                  }))
          }
        />
        <ErrorBanner error={error} />
        <div className="workbench-actions operation-plan-save">
          <button form={formId} className="button primary" disabled={busy || !plan.name.trim()}>
            {busy ? '保存中' : '保存方案版本'}
          </button>
        </div>
      </div>
    </Section>
  );
}

function PlanViewer({
  plan,
  user,
  initialVersion,
  onClose,
  onEdit,
}: {
  plan: CanvasPlan;
  user: User;
  initialVersion: number;
  onClose: () => void;
  onEdit: () => void;
}) {
  const versions = useResource<PlanVersion[]>(`/operation-plans/${plan.id}/versions`);
  const [version, setVersion] = useState(initialVersion);
  const selected = versions.data?.find((item) => item.version === version);
  const definition = selected ?? (version === plan.currentVersion ? plan : undefined);
  const canEdit = user.role !== 'VIEWER';
  return (
    <Section
      title={definition?.name ?? plan.name}
      body="compact"
      action={
        <button className="button compact" onClick={onClose}>
          <ArrowLeft size={16} />
          返回方案列表
        </button>
      }
    >
      <div className="operation-plan-view">
        <div className="operation-plan-view-actions">
          <Field label="方案版本">
            <select value={version} onChange={(event) => setVersion(Number(event.target.value))}>
              {versions.data?.length ? (
                versions.data.map(({ version: value, createdAt }) => (
                  <option key={value} value={value}>
                    v{value} · {formatTime(createdAt)}
                  </option>
                ))
              ) : (
                <option value={version}>v{version}</option>
              )}
            </select>
          </Field>
          {canEdit && plan.enabled !== false && (
            <a
              className="button primary"
              href={`#/operations/tasks?planId=${encodeURIComponent(plan.id)}&version=${version}`}
            >
              <CirclePlay size={16} />
              执行任务
            </a>
          )}
          {canEdit && (
            <button className="button compact edit-action" onClick={onEdit}>
              <Pencil size={15} />
              编辑最新版本
            </button>
          )}
        </div>
        <ErrorBanner error={versions.error} retry={versions.reload} />
        {definition ? (
          <>
            {(definition.description || definition.osRequirements) && (
              <div className="operation-plan-description">
                {definition.description && <p>{definition.description}</p>}
                {definition.osRequirements && (
                  <span className="field-note">适用系统 · {definition.osRequirements}</span>
                )}
              </div>
            )}
            <PlanExecutionEditor
              key={version}
              plan={definition}
              name={definition.name ?? plan.name}
            />
            {Boolean(definition.parameters?.length) && (
              <p className="field-note">
                运行参数 · {definition.parameters?.map(({ name }) => name).join('、')}
              </p>
            )}
          </>
        ) : versions.loading ? (
          <Loading />
        ) : (
          <Empty title="找不到指定版本" description="请从版本列表中选择可用版本。" />
        )}
      </div>
    </Section>
  );
}

function ConversationPlanDraft({
  conversation,
  role,
  messageId,
  onClose,
}: {
  conversation: string;
  role: User['role'];
  messageId: string;
  onClose: () => void;
}) {
  const messages = useResource<{ id: string; role: string; content: string }[]>(
    `/ai/conversations/${encodeURIComponent(conversation)}/messages`,
  );
  if (messages.loading) return <Loading />;
  if (messages.error) return <ErrorBanner error={messages.error} retry={messages.reload} />;
  const source = messages.data?.find((item) => item.id === messageId && item.role === 'TOOL');
  let draft: PlanInput | undefined;
  if (source) {
    try {
      const result = JSON.parse(source.content);
      if (
        result?.type === 'OPERATION_PLAN' &&
        Array.isArray(result.definition?.canvas?.nodes) &&
        Array.isArray(result.definition.canvas.edges) &&
        Array.isArray(result.definition.canvas.endpoints)
      ) {
        draft = result.definition;
      }
    } catch {
      /* A tool message may contain a plain text response. */
    }
  }
  if (draft) return <PlanEditor role={role} initial={draft} onClose={onClose} onSaved={onClose} />;
  return (
    <Section
      title="运维方案草稿"
      action={
        <button className="button compact" onClick={onClose}>
          返回方案列表
        </button>
      }
    >
      <Empty title="找不到可编辑的方案草稿" description="请在助手会话中选择一份运维方案草稿。" />
    </Section>
  );
}

export function OperationPlanWorkspace({ user, query }: { user: User; query: URLSearchParams }) {
  const resource = useResource<CanvasPlan[]>('/operation-plans');
  const creating = query.get('new') === 'plan' && user.role !== 'VIEWER';
  const [editor, setEditor] = useState<{ start: PlanInput; id?: string } | undefined>(() =>
    creating ? { start: starterPlan() } : undefined,
  );
  const [view, setView] = useState<{ id: string; version?: number } | undefined>(() => {
    const id = query.get('planId');
    return id ? { id, version: Number(query.get('version')) || undefined } : undefined;
  });
  const [archive, setArchive] = useState<CanvasPlan>();
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  const canEdit = user.role !== 'VIEWER';
  const viewing = resource.data?.find(({ id }) => id === view?.id);
  const conversation = query.get('draftConversation');
  const messageId = query.get('draftMessage');
  const returnToList = () => navigate('/operations/plans');
  function edit(plan: CanvasPlan) {
    const {
      id,
      name,
      description,
      category,
      osRequirements,
      canvas,
      projectId,
      entryStartId,
      legacyParameters,
    } = plan;
    setView(undefined);
    setEditor({
      id,
      start: {
        name,
        description,
        category,
        osRequirements: osRequirements ?? '',
        canvas,
        projectId,
        entryStartId,
        legacyParameters,
      },
    });
  }
  async function archivePlan() {
    if (!archive) return;
    setBusy(true);
    setError('');
    try {
      await remove(`/operation-plans/${archive.id}`);
      setArchive(undefined);
      await resource.reload();
    } catch (caught) {
      setError(message(caught));
    } finally {
      setBusy(false);
    }
  }
  if (canEdit && conversation && messageId)
    return (
      <ConversationPlanDraft
        role={user.role}
        conversation={conversation}
        messageId={messageId}
        onClose={returnToList}
      />
    );
  if (editor)
    return (
      <PlanEditor
        role={user.role}
        initial={editor.start}
        id={editor.id}
        onClose={() => (creating ? returnToList() : setEditor(undefined))}
        onSaved={() => {
          if (creating) return returnToList();
          setEditor(undefined);
          void resource.reload();
        }}
      />
    );
  if (view && viewing)
    return (
      <PlanViewer
        plan={viewing}
        user={user}
        initialVersion={view.version ?? viewing.currentVersion}
        onEdit={() => edit(viewing)}
        onClose={() => (query.has('planId') ? returnToList() : setView(undefined))}
      />
    );
  return (
    <div className="operation-plan-workspace">
      <ErrorBanner error={resource.error} retry={resource.reload} />
      {view && !resource.loading && !viewing && <ErrorBanner error="找不到指定的运维方案。" />}
      <Section
        title="运维方案"
        action={
          canEdit && (
            <div className="operation-plan-list-actions">
              <button
                className="button secondary add-action"
                onClick={() => navigate('/operations/plans?new=plan')}
              >
                <Plus size={16} />
                创建方案
              </button>
            </div>
          )
        }
      >
        {resource.loading ? (
          <Loading />
        ) : !resource.data?.length ? (
          <Empty
            title="暂无运维方案"
            description={canEdit ? '创建方案后可在执行任务中选择使用。' : ''}
          />
        ) : (
          <div className="resource-list operation-plan-list">
            {resource.data.map((plan) => (
              <div key={plan.id}>
                <span className="resource-avatar">
                  <Workflow size={18} />
                </span>
                <div>
                  <strong>{plan.name}</strong>
                  <small>{plan.description || plan.osRequirements}</small>
                </div>
                <span className="tag">
                  {plan.enabled === false ? '已归档' : `v${plan.currentVersion}`}
                </span>
                <span className="row-actions row-actions-end">
                  <button
                    className="button compact"
                    onClick={() => setView({ id: plan.id, version: plan.currentVersion })}
                  >
                    查看执行链
                  </button>
                  {canEdit && (
                    <button
                      className="button small icon-button edit-action"
                      aria-label={`编辑 ${plan.name}`}
                      onClick={() => edit(plan)}
                    >
                      <Pencil size={16} />
                    </button>
                  )}
                  {canEdit && plan.enabled !== false && (
                    <DeleteIconButton
                      label={`归档 ${plan.name}`}
                      onClick={() => {
                        setError('');
                        setArchive(plan);
                      }}
                    />
                  )}
                </span>
              </div>
            ))}
          </div>
        )}
      </Section>
      {archive && (
        <Confirm
          title="归档运维方案"
          description={`归档「${archive.name}」，保留版本和运行记录。`}
          onClose={() => !busy && setArchive(undefined)}
          onConfirm={archivePlan}
          error={error}
          busy={busy}
          destructive
          label="归档"
        />
      )}
    </div>
  );
}
