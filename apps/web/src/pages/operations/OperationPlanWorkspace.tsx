import { useId, useState, type FormEvent } from 'react';
import { ArrowLeft, CirclePlay, Pencil, Plus, Sparkles, Workflow } from 'lucide-react';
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
import type { GraphCanvas } from '../execution-graph/execution-graph-definition';
import { ProjectGraphEditor } from '../execution-graph/editor/ExecutionGraphEditor';
import { makeNode } from '../execution-graph/editor/graph-presets';
import { simplifiedModel } from '../execution-graph/simplified-flow';
import { BatchTargetPicker, useBatchTargetResources, type TargetSelection } from './BatchTargets';
import { resolveSelectedServerIds } from './CompactTargetPicker';
import { TargetedOperationsAI } from './TargetedOperationsAI';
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
type Advice = {
  targets: { serverId: string; name: string; os?: string; manager?: string }[];
  notes?: string;
} & (
  | { kind: 'RECOMMENDATION'; plan: Pick<CanvasPlan, 'id' | 'name'> & { version: number } }
  | { kind: 'DRAFT'; draft: PlanInput }
  | { kind: 'ADVICE' | 'UNAVAILABLE' }
);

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
  onChange,
}: {
  plan: PlanGraph;
  name: string;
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
      <ProjectGraphEditor
        context="operation-plan"
        canvas={canvas}
        project={editorProject}
        canEdit={Boolean(onChange)}
        initialFlowId={entryStartId}
        onChange={onChange ?? (() => {})}
      />
    </div>
  );
}

function PlanAssistant({
  user,
  initialSelection,
  onDraft,
  onView,
}: {
  user: User;
  initialSelection: TargetSelection;
  onDraft: (draft: PlanInput) => void;
  onView: (id: string, version: number) => void;
}) {
  const [selection, setSelection] = useState(initialSelection);
  const [instructions, setInstructions] = useState('');
  const [advice, setAdvice] = useState<Advice>();
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  const targets = useBatchTargetResources();
  const hasTargets = Boolean(selection.serverIds?.length || selection.groupIds?.length);
  const serverIds = [...resolveSelectedServerIds(selection, targets.groups.data ?? [])].sort();
  async function suggest(event: FormEvent) {
    event.preventDefault();
    setBusy(true);
    setError('');
    setAdvice(undefined);
    try {
      setAdvice(
        await post<Advice>('/operation-plans/ai-assist', {
          serverIds: selection.serverIds,
          groupIds: selection.groupIds,
          instructions: instructions.trim(),
        }),
      );
    } catch (caught) {
      setError(message(caught));
    } finally {
      setBusy(false);
    }
  }
  const planForm = (
    <div className="operation-plan-assistant-body">
      <form className="operation-plan-assistant" onSubmit={suggest}>
        <Field label={hasTargets ? '运维要求' : '问题或运维要求'}>
          <textarea
            value={instructions}
            disabled={busy}
            onChange={(event) => {
              setInstructions(event.target.value);
              setAdvice(undefined);
            }}
            rows={3}
            maxLength={2000}
            placeholder={
              hasTargets
                ? '为所选服务器生成安装 Nginx 的方案'
                : '例如：如何排查磁盘占用？或帮我生成适用于不同 Linux 发行版的 Nginx 安装执行链。'
            }
            required
          />
        </Field>
        <div className="workbench-actions operation-plan-assistant-actions">
          <button className="button primary" disabled={busy || !instructions.trim()}>
            <Sparkles size={16} />
            {busy ? '正在获取回答…' : hasTargets ? '检查目标并获取建议' : '发送'}
          </button>
        </div>
        {error && (
          <div className="operation-plan-assistant-error">
            <ErrorBanner error={error} />
          </div>
        )}
      </form>
      {advice && (
        <div className="operation-plan-advice" role="status">
          {advice.targets.length > 0 && (
            <div className="operation-plan-target-facts">
              {advice.targets.map(({ serverId, name, os, manager }) => (
                <span key={serverId}>
                  {name} · {os ?? '未知发行版'} · {manager ?? '无已识别包管理器'}
                </span>
              ))}
            </div>
          )}
          {advice.kind === 'ADVICE' && <strong>AI 回答</strong>}
          {advice.notes && <p className="operation-plan-advice-notes">{advice.notes}</p>}
          {advice.kind === 'RECOMMENDATION' && (
            <button
              className="button secondary"
              type="button"
              onClick={() => onView(advice.plan.id, advice.plan.version)}
            >
              查看 {advice.plan.name} · v{advice.plan.version}
            </button>
          )}
          {advice.kind === 'DRAFT' && (
            <button
              className="button secondary add-action"
              type="button"
              onClick={() => onDraft(advice.draft)}
            >
              新建方案并审阅草案
            </button>
          )}
        </div>
      )}
    </div>
  );
  return (
    <div className="operation-plan-workspace">
      <Section title="AI 助手" body="compact">
        <div className="operation-plan-assistant-targets">
          <BatchTargetPicker
            label="操作服务器（可选）"
            selection={selection}
            resources={targets}
            disabled={busy}
            onChange={(next) => {
              setSelection(next);
              setAdvice(undefined);
              setError('');
            }}
          />
          <p className="field-note">
            {hasTargets
              ? '对话仅使用当前选定的服务器。'
              : '可直接提问，也可生成在运行时选择目标的运维执行链。'}
          </p>
        </div>
        {!hasTargets && planForm}
      </Section>
      {hasTargets && (
        <>
          {targets.servers.loading || targets.groups.loading ? (
            <Loading />
          ) : serverIds.length ? (
            <TargetedOperationsAI key={serverIds.join(',')} user={user} serverIds={serverIds} />
          ) : (
            <ErrorBanner error="所选服务器分组中没有可用的服务器。" />
          )}
          <details className="panel operation-ai-plan-options">
            <summary>生成或推荐运维方案</summary>
            {planForm}
          </details>
        </>
      )}
    </div>
  );
}

function PlanEditor({
  initial,
  id,
  backLabel = '返回方案列表',
  onClose,
  onSaved,
}: {
  initial: PlanInput;
  id?: string;
  backLabel?: string;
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
          {backLabel}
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
  backLabel = '返回方案列表',
  onClose,
  onEdit,
}: {
  plan: CanvasPlan;
  user: User;
  initialVersion: number;
  backLabel?: string;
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
          {backLabel}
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

export function OperationPlanWorkspace({
  user,
  assistantSelection,
}: {
  user: User;
  assistantSelection?: TargetSelection;
}) {
  const resource = useResource<CanvasPlan[]>('/operation-plans');
  const [editor, setEditor] = useState<{ start: PlanInput; id?: string }>();
  const [view, setView] = useState<{ id: string; version: number }>();
  const [archive, setArchive] = useState<CanvasPlan>();
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  const canEdit = user.role !== 'VIEWER';
  const viewing = resource.data?.find(({ id }) => id === view?.id);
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
  if (editor)
    return (
      <PlanEditor
        initial={editor.start}
        id={editor.id}
        backLabel={assistantSelection ? '返回 AI 助手' : undefined}
        onClose={() => setEditor(undefined)}
        onSaved={() => {
          setEditor(undefined);
          if (assistantSelection) navigate('/operations/plans');
          else void resource.reload();
        }}
      />
    );
  if (view && viewing)
    return (
      <PlanViewer
        plan={viewing}
        user={user}
        initialVersion={view.version}
        backLabel={assistantSelection ? '返回 AI 助手' : undefined}
        onEdit={() => edit(viewing)}
        onClose={() => setView(undefined)}
      />
    );
  if (assistantSelection)
    return canEdit ? (
      <PlanAssistant
        user={user}
        initialSelection={assistantSelection}
        onDraft={(start) => setEditor({ start })}
        onView={(id, version) => setView({ id, version })}
      />
    ) : (
      <Empty title="需要运维权限" description="操作员和管理员可使用运维 AI 助手。" />
    );
  return (
    <div className="operation-plan-workspace">
      <ErrorBanner error={resource.error} retry={resource.reload} />
      <Section
        title="运维方案"
        action={
          canEdit && (
            <div className="operation-plan-list-actions">
              <a className="button compact" href="#/operations/ai">
                <Sparkles size={16} />
                AI 助手
              </a>
              <button
                className="button secondary add-action"
                onClick={() => setEditor({ start: starterPlan() })}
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
