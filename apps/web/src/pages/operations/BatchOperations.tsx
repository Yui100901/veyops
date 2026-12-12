import { SavedTargetPicker, SavedTargetChanges } from './SavedTargetPicker';
import { useState, type FormEvent } from 'react';
import { Play } from 'lucide-react';
import { ApiError, formatTime, message, navigate, post, useResource, useRoute } from '../../api';
import { ResourceCreateLink } from '../../ResourceCreateLink';
import { ErrorBanner, Field, Loading, PageHeader, Section } from '../../components';
import type {
  OperationParameter,
  OperationStep,
  ParameterValue,
  Plan,
  ProjectDetail,
  Task,
  User,
} from '../../models';
import {
  BatchTargetPicker,
  ResolvedTargets,
  useBatchSelection,
  type TargetPreview,
  type TargetSelection,
} from './BatchTargets';
import { OperationPlanWorkspace } from './OperationPlanWorkspace';
import {
  graphKey,
  isReleaseNode,
  type GraphCanvas,
  type GraphFlow,
} from '../execution-graph/execution-graph-definition';
import { executionFlowTaskPath } from '../execution-graph/graph-workbench-context';
import { GraphFieldValue } from '../execution-graph/editor/ExecutionGraphFields';
import { pathHighlight } from '../execution-graph/editor/execution-graph-draft-impact';
import { ExecutionPlan, type Preview } from '../execution-graph/run/ExecutionGraphPreview';
import { WorkspaceHistoryInput } from '../execution-graph/run/WorkspaceHistoryInput';
import {
  simplifiedArtifactParameterKey,
  simplifiedArtifactRuntimeInputs,
  simplifiedReleaseInput,
  simplifiedWorkspaceInput,
} from '../execution-graph/simplified-flow';
import { OperationSchedulesPage } from './OperationSchedules';
import { TerminalCommands } from './TerminalCommands';
import { monitorEventPath } from '../service-monitor/service-monitor-route';
import { operationsTabs, type OperationsTab } from './operation-routes';
import './operation-workspace.css';

interface CommandReuse {
  name: string;
  command: string;
  selection: TargetSelection;
  previousTargetHash?: string;
  previousTargets: TargetPreview['targets'];
}
type EventContext = {
  id: string;
  monitorId: string;
  locationId: string;
  serverId: string;
  serverName: string;
  message: string;
};

interface PlanVersion {
  id: string;
  version: number;
  createdAt: number;
  parameters?: OperationParameter[];
  canvas?: GraphCanvas;
  sharedExecution?: boolean;
  projectId?: string;
  entryStartId?: string;
}

type OperationGraphRun = {
  kind: 'EXECUTION_GRAPH';
  projectId: string;
  runs: { runId: string; serverId: string }[];
};
type OperationGraphPreview = {
  configurationHash: string;
  targets: { serverId: string; preview: Preview }[];
};

function selectedFlow(version?: PlanVersion): GraphFlow | undefined {
  const canvas = version?.sharedExecution ? version.canvas : undefined;
  const id = version?.entryStartId;
  const path = canvas && pathHighlight(canvas, id);
  const start = canvas?.nodes.find((node) => node.id === id && node.type === 'START');
  if (!canvas || !start || !path) return;
  return {
    model: canvas.model,
    id: start.id,
    name: start.name,
    nodes: canvas.nodes.filter((node) => path.nodes.has(node.id)),
    edges: canvas.edges.filter((_edge, index) => path.edges.has(index)),
  };
}

interface TaskReview {
  targets: TargetPreview;
  confirmationId?: string;
  plan?: {
    planRevision?: number;
    configurationHash?: string;
    id: string;
    name: string;
    version: number;
    parameters: Record<string, ParameterValue>;
    steps: Pick<OperationStep, 'name' | 'command'>[];
    graph?: OperationGraphPreview;
    idempotencyKey: string;
  };
}

function hasTargets(selection: TargetSelection) {
  return Boolean(
    selection.savedTargetId || selection.serverIds?.length || selection.groupIds?.length,
  );
}

function operationParameters(form: FormData, definitions: OperationParameter[]) {
  const parameters: Record<string, ParameterValue> = {};
  for (const definition of definitions) {
    const value = String(form.get(definition.name) ?? '');
    if (value === '' && definition.type !== 'STRING') continue;
    parameters[definition.name] =
      definition.type === 'BOOLEAN'
        ? value === 'true'
        : definition.type === 'NUMBER'
          ? Number(value)
          : value;
  }
  return parameters;
}

function ParameterField({ parameter }: { parameter: OperationParameter }) {
  const defaultValue = parameter.defaultValue === undefined ? '' : String(parameter.defaultValue);
  return (
    <Field label={parameter.name} hint={parameter.description} required={parameter.required}>
      {parameter.type === 'BOOLEAN' ? (
        <select name={parameter.name} required={parameter.required} defaultValue={defaultValue}>
          <option value="">未指定</option>
          <option value="true">是</option>
          <option value="false">否</option>
        </select>
      ) : (
        <input
          name={parameter.name}
          type={parameter.type === 'NUMBER' ? 'number' : 'text'}
          step={parameter.type === 'NUMBER' ? 'any' : undefined}
          defaultValue={defaultValue}
          required={parameter.required}
        />
      )}
    </Field>
  );
}

export function OperationsCenterPage({ tab, user }: { tab: OperationsTab; user: User }) {
  const query = new URLSearchParams(useRoute().split('?')[1]);
  const sourceTask = query.get('sourceTask');
  const reuseId = sourceTask ? null : query.get('reuse');
  const planId = query.get('planId') ?? '';
  const reviewVersion = Number(query.get('version')) || undefined;
  const activeTab = tab === 'commands' && reuseId ? 'tasks' : tab;
  return (
    <>
      <PageHeader
        title="运维命令"
        description="在终端执行命令，或提交脚本和运维方案到任务中心。"
        action={
          <a href="#/tasks" className="button secondary">
            查看执行记录
          </a>
        }
      />
      <nav className="record-tabs" aria-label="运维中心">
        {(Object.keys(operationsTabs) as OperationsTab[]).map((key) => (
          <a
            key={key}
            href={`#/operations/${key}`}
            className={key === activeTab ? 'active' : ''}
            aria-current={key === activeTab ? 'page' : undefined}
          >
            {operationsTabs[key]}
          </a>
        ))}
      </nav>
      {activeTab === 'commands' ? (
        <TerminalCommands user={user} />
      ) : activeTab === 'tasks' ? (
        <CommandWorkspace
          key={query.toString()}
          user={user}
          sourceTask={sourceTask}
          serverIds={query.getAll('server')}
          reuseId={reuseId}
          planId={sourceTask ? '' : planId}
          eventId={sourceTask ? null : query.get('eventId')}
          reviewVersion={reviewVersion}
        />
      ) : activeTab === 'schedules' ? (
        <OperationSchedulesPage user={user} />
      ) : (
        <OperationPlanWorkspace key={query.toString()} user={user} query={query} />
      )}
    </>
  );
}

function CommandWorkspace({
  sourceTask,
  serverIds,
  eventId,
  user,
  reuseId,
  planId,
  reviewVersion,
}: {
  sourceTask: string | null;
  serverIds: string[];
  eventId: string | null;
  user: User;
  reuseId: string | null;
  planId: string;
  reviewVersion?: number;
}) {
  const reusable = useResource<CommandReuse>(
    reuseId && user.role !== 'VIEWER'
      ? `/tasks/${encodeURIComponent(reuseId)}/command-reuse`
      : null,
  );
  const event = useResource<EventContext>(
    eventId ? '/service-monitor-events/' + encodeURIComponent(eventId) + '/context' : null,
  );
  if (eventId && !event.data)
    return event.loading ? (
      <Loading />
    ) : (
      <ErrorBanner error={event.error || '告警不可用'} retry={event.reload} />
    );
  if (reuseId && reusable.loading) return <Loading />;
  return (
    <>
      <ErrorBanner error={reusable.error} retry={reusable.reload} />
      <CommandTaskPage
        sourceTask={sourceTask}
        serverIds={serverIds}
        eventContext={event.data ?? undefined}
        user={user}
        reuse={reusable.data ?? undefined}
        initialPlanId={planId}
        initialVersion={reviewVersion}
      />
    </>
  );
}

function CommandTaskPage({
  sourceTask,
  serverIds,
  eventContext,
  user,
  reuse,
  initialPlanId,
  initialVersion,
}: {
  sourceTask: string | null;
  serverIds: string[];
  eventContext?: EventContext;
  user: User;
  reuse?: CommandReuse;
  initialPlanId: string;
  initialVersion?: number;
}) {
  const source = sourceTask
    ? { serverIds }
    : eventContext
      ? { serverIds: [eventContext.serverId] }
      : reuse?.selection;
  const previousSelector = Boolean(
    source?.deploymentTargetIds?.length ||
    source?.tags?.length ||
    source?.projectIds?.length ||
    source?.environmentIds?.length,
  );
  const { selection, setSelection } = useBatchSelection(
    previousSelector ? { serverIds: reuse?.previousTargets.map(({ id }) => id) } : source,
  );
  const [command, setCommand] = useState(reuse?.command ?? '');
  const [name, setName] = useState(reuse?.name ?? '');
  const [planId, setPlanId] = useState(initialPlanId);
  const [versionNumber, setVersionNumber] = useState(initialVersion);
  const [review, setReview] = useState<TaskReview>();
  const [started, setStarted] = useState<OperationGraphRun>();
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  const [lastPreview, setLastPreview] = useState<Pick<TargetPreview, 'targets' | 'targetHash'>>();
  const canEdit = user.role !== 'VIEWER';
  const plans = useResource<Plan[]>(canEdit ? '/operation-plans' : null);
  const availablePlans = (plans.data ?? []).filter((plan) => plan.enabled !== false);
  const plan = availablePlans.find(({ id }) => id === planId);
  const planEndpoint = plan ? `/operation-plans/${encodeURIComponent(plan.id)}` : null;
  const versions = useResource<PlanVersion[]>(planEndpoint ? `${planEndpoint}/versions` : null);
  const version = versions.data?.find(
    (item) => item.version === (versionNumber ?? plan?.currentVersion),
  );
  const flow = selectedFlow(version);
  const execution = flow?.nodes.find(({ type }) => type === 'START')?.start;
  const fixedServerIds =
    execution?.execution?.serverIds ??
    (execution?.execution?.serverId ? [execution.execution.serverId] : []);
  const targetsSelection = fixedServerIds.length ? { serverIds: fixedServerIds } : selection;
  const conflict =
    !!eventContext &&
    fixedServerIds.length > 0 &&
    (fixedServerIds.length !== 1 || fixedServerIds[0] !== eventContext.serverId);
  const project = useResource<ProjectDetail>(
    version?.projectId ? `/projects/${version.projectId}/delivery-context` : null,
  );
  const releaseField = flow && simplifiedReleaseInput(flow);
  const runtimeArtifacts = simplifiedArtifactRuntimeInputs(execution);
  const artifactDefinitions = new Map(
    execution?.artifacts?.map((artifact) => [
      simplifiedArtifactParameterKey(artifact),
      artifact.artifactDefinitionId,
    ]),
  );
  const requiresUpstreamArtifacts = execution?.artifacts?.some(
    ({ source }) => source === 'UPSTREAM',
  );
  const workspaceField = flow && simplifiedWorkspaceInput(flow);
  const [artifact, setArtifact] = useState<{ versionId: string; value?: string }>();
  const [artifactParameters, setArtifactParameters] = useState<{
    versionId: string;
    values: Record<string, string>;
  }>();
  const selectedArtifactParameters =
    artifactParameters?.versionId === version?.id ? (artifactParameters?.values ?? {}) : {};
  const [history, setHistory] = useState<{ versionId: string; value?: string }>();
  const selectedArtifact =
    artifact?.versionId === version?.id ? artifact?.value : releaseField?.defaultValue;
  const useHistory = Boolean(
    workspaceField && (workspaceField.required || history?.versionId === version?.id),
  );
  const selectedWorkspace = history?.versionId === version?.id ? history?.value : undefined;
  const preview = review?.targets;
  const editing = canEdit && !busy && !review;
  const TargetPicker =
    canEdit && !eventContext && !fixedServerIds.length ? SavedTargetPicker : BatchTargetPicker;
  const ready =
    (!eventContext || (!!plan && !conflict)) &&
    editing &&
    hasTargets(targetsSelection) &&
    (planId
      ? Boolean(version) &&
        !requiresUpstreamArtifacts &&
        runtimeArtifacts.every(({ id }) => Boolean(selectedArtifactParameters[id])) &&
        (!releaseField?.required || !!selectedArtifact) &&
        (!useHistory || !!selectedWorkspace)
      : Boolean(command.trim()));
  const comparison =
    lastPreview ??
    (reuse && { targets: reuse.previousTargets, targetHash: reuse.previousTargetHash });
  const added =
    preview?.targets.filter(
      (target) => comparison && !comparison.targets.some(({ id }) => target.id === id),
    ) ?? [];
  const removed =
    comparison?.targets.filter(
      (target) => preview && !preview.targets.some(({ id }) => target.id === id),
    ) ?? [];
  const changed =
    preview?.targets.filter((target) =>
      comparison?.targets.some(
        ({ id, host, name }) => id === target.id && (host !== target.host || name !== target.name),
      ),
    ) ?? [];

  async function prepare(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (!ready) return;
    const executionPlan: TaskReview['plan'] =
      plan && version
        ? {
            id: plan.id,
            name: plan.name,
            version: version.version,
            idempotencyKey: graphKey('ops'),
            parameters: {
              ...operationParameters(new FormData(event.currentTarget), version.parameters ?? []),
              ...selectedArtifactParameters,
              ...(releaseField &&
                typeof selectedArtifact === 'string' && { artifactId: selectedArtifact }),
              ...(useHistory && selectedWorkspace && { workspaceArtifactId: selectedWorkspace }),
            },
            steps:
              version.canvas?.nodes.flatMap(({ name, shell, build, deploy, healthCheck }) =>
                [
                  shell?.command,
                  build?.installCommand,
                  build?.buildCommand,
                  deploy?.stopCommand,
                  deploy?.startCommand,
                  healthCheck?.command,
                ]
                  .filter((command): command is string => Boolean(command))
                  .map((command) => ({ name, command })),
              ) ?? [],
          }
        : undefined;
    setBusy(true);
    setError('');
    setStarted(undefined);
    try {
      const targets = await post<TargetPreview>('/commands/preview', {
        ...targetsSelection,
        ...(sourceTask && { sourceTaskId: sourceTask }),
      });
      if (targets.count > 0 && executionPlan) {
        const proposal = await post<{
          graph?: OperationGraphPreview;
          steps?: Pick<OperationStep, 'name' | 'command'>[];
          planRevision?: number;
          configurationHash?: string;
        }>(`${planEndpoint}/preview`, {
          ...targetsSelection,
          ...(eventContext && { monitorEventId: eventContext.id }),
          confirmed: true,
          expectedTargetHash: targets.targetHash,
          version: executionPlan.version,
          parameters: executionPlan.parameters,
        });
        executionPlan.graph = proposal.graph;
        if (proposal.steps) executionPlan.steps = proposal.steps;
        executionPlan.planRevision = proposal.planRevision;
        executionPlan.configurationHash =
          proposal.graph?.configurationHash ?? proposal.configurationHash;
      }
      setReview({
        targets,
        plan: executionPlan,
        ...(targets.count > 0 && { confirmationId: graphKey('command') }),
      });
    } catch (err) {
      setError(message(err));
    } finally {
      setBusy(false);
    }
  }

  async function execute() {
    if (!review || !review.targets.count || !canEdit || busy) return;
    setBusy(true);
    setError('');
    try {
      const confirmed = {
        ...targetsSelection,
        expectedTargetHash: review.targets.targetHash,
        confirmed: true,
      };
      const task = review.plan
        ? await post<Task | OperationGraphRun>(
            `/operation-plans/${encodeURIComponent(review.plan.id)}/run`,
            {
              ...(eventContext && { monitorEventId: eventContext.id }),
              ...confirmed,
              version: review.plan.version,
              expectedPlanRevision: review.plan.planRevision,
              parameters: review.plan.parameters,
              expectedConfigurationHash: review.plan.configurationHash,
              idempotencyKey: review.plan.idempotencyKey,
            },
          )
        : await post<Task>('/commands/execute', {
            ...confirmed,
            ...(sourceTask && { sourceTaskId: sourceTask }),
            confirmationId: review.confirmationId,
            name: name.trim() || '执行命令任务',
            command,
          });
      if ('kind' in task && task.kind === 'EXECUTION_GRAPH') {
        setLastPreview(review.targets);
        setStarted(task);
        setReview(undefined);
      } else if ('id' in task)
        navigate(
          `/tasks/${task.id}` +
            (eventContext ? '?' + new URLSearchParams({ eventId: eventContext.id }) : ''),
        );
    } catch (err) {
      if (err instanceof ApiError && [400, 409].includes(err.status)) {
        setLastPreview(review.targets);
        setReview(undefined);
      }
      setError(message(err));
    } finally {
      setBusy(false);
    }
  }

  return (
    <div className="workbench-stack">
      {sourceTask && (
        <a className="back-link" href={'#/tasks/' + encodeURIComponent(sourceTask)}>
          返回来源任务
        </a>
      )}
      {eventContext && (
        <div className="workbench-actions">
          <a className="back-link" href={'#' + monitorEventPath(eventContext)}>
            返回告警位置
          </a>
          <span>
            {eventContext.serverName} · {eventContext.message}
          </span>
        </div>
      )}
      {conflict && (
        <ErrorBanner error="此方案的固定服务器与告警位置冲突，请选择适用于该服务器的方案。" />
      )}
      <ErrorBanner error={plans.error} retry={plans.reload} />
      {started && (
        <Section title="执行流已入队" body="compact">
          <div className="workbench-actions">
            {started.runs.map(({ runId, serverId }) => (
              <a
                className="button secondary small"
                key={runId}
                href={
                  '#' +
                  executionFlowTaskPath(started.projectId, runId) +
                  (eventContext ? '?' + new URLSearchParams({ eventId: eventContext.id }) : '')
                }
              >
                {lastPreview?.targets.find(({ id }) => id === serverId)?.name ??
                  `查看 ${serverId.slice(0, 8)} 的运行`}
              </a>
            ))}
          </div>
        </Section>
      )}
      <form onSubmit={prepare}>
        <Section title="执行任务" className="operations-task-command" body="compact">
          <div className="command-options">
            <div className="operation-form-grid">
              <div className="operation-task-targets" role="group" aria-label="执行目标">
                <span className="operation-task-field-label">执行目标</span>
                <TargetPicker
                  selection={targetsSelection}
                  onChange={setSelection}
                  disabled={!editing || !!sourceTask || !!eventContext || fixedServerIds.length > 0}
                />
                {fixedServerIds.length > 0 && (
                  <p className="field-note">该版本使用开始节点配置的固定目标。</p>
                )}
              </div>
              {canEdit && (
                <div className="operation-resource-field">
                  <Field label="任务内容">
                    <select
                      value={planId}
                      disabled={!editing || !!sourceTask}
                      onChange={(event) => {
                        setPlanId(event.target.value);
                        setVersionNumber(undefined);
                        setError('');
                      }}
                    >
                      <option value="">
                        {eventContext ? '选择已发布运维方案' : '编写 Shell 命令'}
                      </option>
                      {planId && !plan && <option value={planId}>运维方案不可用</option>}
                      {availablePlans.map(({ id, name: label }) => (
                        <option key={id} value={id}>
                          {label}
                        </option>
                      ))}
                    </select>
                  </Field>
                  {editing && (
                    <ResourceCreateLink href="#/operations/plans?new=plan" onReturn={plans.reload}>
                      新建运维方案
                    </ResourceCreateLink>
                  )}
                </div>
              )}
              {planId && !!versions.data?.length && (
                <Field label="执行版本">
                  <select
                    value={version?.version ?? ''}
                    disabled={!editing}
                    onChange={(event) => setVersionNumber(Number(event.target.value))}
                  >
                    {!version && (
                      <option value="" disabled>
                        请选择版本
                      </option>
                    )}
                    {versions.data.map((item) => (
                      <option key={item.id} value={item.version}>
                        v{item.version} · {formatTime(item.createdAt)}
                      </option>
                    ))}
                  </select>
                </Field>
              )}
            </div>
            {eventContext && !planId ? null : planId ? (
              <fieldset disabled={!editing} className="task-plan-fields">
                <ErrorBanner error={versions.error} retry={versions.reload} />
                {versions.loading && <Loading />}
                {!!version?.parameters?.length && (
                  <div className="form-grid" key={version.id}>
                    {version.parameters.map((parameter) => (
                      <ParameterField key={parameter.name} parameter={parameter} />
                    ))}
                  </div>
                )}
                {project.data && releaseField && version && (
                  <GraphFieldValue
                    project={project.data}
                    field={releaseField}
                    value={selectedArtifact}
                    change={(value) =>
                      setArtifact({
                        versionId: version.id,
                        value: typeof value === 'string' ? value : undefined,
                      })
                    }
                    scope={{
                      serviceId: execution?.release?.serviceId,
                      targets: targetsSelection,
                      deliveryMethod: flow?.nodes.find(isReleaseNode)?.deploy?.method,
                    }}
                    disabled={!editing}
                    checkRequired
                    artifactInstancesOnly
                  />
                )}
                {requiresUpstreamArtifacts && (
                  <p className="field-note">此执行流使用上游产物，需要通过上游触发器启动。</p>
                )}
                {project.data &&
                  version &&
                  runtimeArtifacts.map((field) => (
                    <div className="graph-fields" key={field.id}>
                      <strong>{field.name}</strong>
                      <GraphFieldValue
                        project={project.data!}
                        field={field}
                        value={selectedArtifactParameters[field.id]}
                        scope={{ artifactDefinitionId: artifactDefinitions.get(field.id) }}
                        disabled={!editing}
                        checkRequired
                        artifactInstancesOnly
                        change={(value) => {
                          const values = { ...selectedArtifactParameters };
                          if (typeof value === 'string') values[field.id] = value;
                          else delete values[field.id];
                          setArtifactParameters({ versionId: version.id, values });
                        }}
                      />
                    </div>
                  ))}
                {project.data && workspaceField && version && (
                  <>
                    {!workspaceField.required && (
                      <label className="checkbox-row">
                        <input
                          type="checkbox"
                          checked={useHistory}
                          onChange={(event) =>
                            setHistory(event.target.checked ? { versionId: version.id } : undefined)
                          }
                        />{' '}
                        从历史目录开始
                      </label>
                    )}
                    {useHistory && (
                      <WorkspaceHistoryInput
                        projectId={project.data.id}
                        projectName={project.data.name}
                        value={selectedWorkspace}
                        change={(value) => setHistory({ versionId: version.id, value })}
                      />
                    )}
                  </>
                )}
              </fieldset>
            ) : (
              <>
                <div className="command-editor">
                  <textarea
                    aria-label="Shell 命令"
                    value={command}
                    onChange={(event) => setCommand(event.target.value)}
                    disabled={!editing}
                    maxLength={65536}
                    spellCheck={false}
                    rows={4}
                    required
                    placeholder="uname -a && uptime"
                  />
                </div>
                <Field label="任务名称（可选）">
                  <input
                    value={name}
                    onChange={(event) => setName(event.target.value)}
                    maxLength={100}
                    disabled={!editing}
                  />
                </Field>
              </>
            )}
            <ErrorBanner error={preview ? '' : error} />
            {!review && (
              <div className="workbench-actions operation-task-submit">
                <button className="button primary" disabled={!ready}>
                  <Play size={16} />
                  预览并执行
                </button>
              </div>
            )}
          </div>
        </Section>
      </form>
      {review && preview && (
        <Section
          title="确认执行目标"
          body="compact"
          subtitle={
            review.plan
              ? `将在 ${preview.count} 台服务器上运行 ${review.plan.name} · v${review.plan.version}`
              : `将在 ${preview.count} 台服务器上运行上方命令`
          }
        >
          <div className="form-stack">
            <SavedTargetChanges savedTarget={preview.savedTarget} />
            {!preview.count && <p role="status">当前条件没有可执行的服务器。</p>}
            <ResolvedTargets preview={preview} />
            {review.plan?.graph?.targets.map(({ serverId, preview: graph }) => (
              <details className="version-entry" key={serverId}>
                <summary>
                  {preview.targets.find(({ id }) => id === serverId)?.name ?? serverId} · 执行路线
                </summary>
                <ul>
                  {graph.nodes.map((node) => (
                    <li key={node.nodeId}>
                      {node.name}
                      {node.selected === false ? ' · 跳过' : ''}
                    </li>
                  ))}
                </ul>
                {project.data && <ExecutionPlan preview={graph} project={project.data} />}
              </details>
            ))}
            {review.plan?.steps.map(({ name: stepName, command: shell }, index) => (
              <details className="version-entry" key={index}>
                <summary>{stepName}</summary>
                <pre className="schedule-command">{shell}</pre>
              </details>
            ))}
            {(added.length > 0 ||
              removed.length > 0 ||
              changed.length > 0 ||
              (comparison?.targetHash && comparison.targetHash !== preview.targetHash)) && (
              <div role="status" className="command-target-changes">
                <strong>
                  {lastPreview ? '执行目标与上次预览有变化' : '执行目标与来源任务有变化'}
                </strong>
                {!!added.length && <p>新增 {added.map(({ name: label }) => label).join('、')}</p>}
                {!!removed.length && (
                  <p>移除 {removed.map(({ name: label }) => label).join('、')}</p>
                )}
                {!!changed.length && (
                  <p>地址或名称变化 {changed.map(({ name: label }) => label).join('、')}</p>
                )}
                {!added.length && !removed.length && !changed.length && (
                  <p>请复核目标的 SSH 配置。</p>
                )}
              </div>
            )}
            <ErrorBanner error={error} />
            <div className="row-actions">
              <button
                type="button"
                className="button secondary"
                disabled={busy}
                onClick={() => {
                  setReview(undefined);
                  setError('');
                }}
              >
                返回编辑
              </button>
              <button
                type="button"
                className="button primary"
                disabled={busy || !preview.count}
                onClick={() => void execute()}
              >
                确认执行
              </button>
            </div>
          </div>
        </Section>
      )}
    </div>
  );
}
