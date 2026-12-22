import { useModule } from '../../modules';
import { lazy, Suspense, useDeferredValue, useEffect, useRef, useState, type Ref } from 'react';
import { NodeTask } from '../nodes/NodeTask';
import { BatchList } from '../nodes/BatchList';
import { SourceLink } from '../nodes/ActionReview';
import { EventReturnLink } from '../service-monitor/MonitorEventDetail';
import {
  ArrowLeft,
  Clock3,
  ListTodo,
  RotateCcw,
  Search,
  Server as ServerIcon,
  ShieldCheck,
  Square,
  Terminal,
} from 'lucide-react';
import {
  activeTask,
  api,
  formatTime,
  message,
  navigate,
  post,
  useResource,
  terminalExecution,
  useTaskLogs,
} from '../../api';
import {
  Confirm,
  DeleteIconButton,
  Empty,
  ErrorBanner,
  Loading,
  PageHeader,
  RefreshButton,
  Section,
  Status,
} from '../../components';
import type { Task, TaskTarget, User } from '../../models';
import { workspaceOrigin } from '../../workspace-navigation';
import { BatchOutcomes } from './BatchOutcomes';
import { TaskTable, taskTypeLabel } from './TaskTable';
import { ImageArchivePreview } from '../images/ImageArchivePreview';
import { deliveryPath, deliveryTaskReturn, readDeliveryScope } from '../delivery/delivery-route';
import { graphWorkbenchPath } from '../execution-graph/graph-workbench-context';
import { RunArtifacts } from '../delivery/Delivery';
import { ConfigFileTask } from '../infrastructure/ConfigFileTask';
import { InteractiveCommandInput } from './InteractiveCommandInput';
import type { DeliveryLogSelection, DeliveryTaskStep } from '../delivery/DeliveryTaskStages';

const DeliveryTaskStages = lazy(() => import('../delivery/DeliveryTaskStages'));

type TaskCenterPage = { items: Task[]; nextBefore: string | null };

function renderTaskLog(
  content: string,
  steps: DeliveryTaskStep[] | undefined,
  stepId: string | undefined,
  selection: Ref<HTMLElement>,
) {
  const nodeSteps = new Set(
    steps?.filter((step) => step.key.startsWith('node:')).map((step) => step.id),
  );
  const segments = content.split(/\[node:([a-f0-9]{8}(?:-[a-f0-9]{4}){3}-[a-f0-9]{12})\] /g);
  return segments.flatMap((segment, index) => {
    if (index % 2) return nodeSteps.has(segment) ? [] : [`[node:${segment}] `];
    if (!stepId || segments[index - 1] !== stepId) return [segment];
    const lineBreak = segment.indexOf('\n');
    const end = lineBreak === -1 ? segment.length : lineBreak;
    return [
      <mark className="delivery-task-log-marker" key={stepId} ref={selection}>
        {segment.slice(0, end)}
      </mark>,
      segment.slice(end),
    ];
  });
}

export function TasksPage() {
  const operations = useModule('operations');
  const [filter, setFilter] = useState('ALL');
  const [search, setSearch] = useState('');
  const [cursors, setCursors] = useState<string[]>([]);
  const query = new URLSearchParams({ status: filter });
  const term = useDeferredValue(search).trim();
  if (term) query.set('q', term);
  const before = cursors.at(-1);
  if (before) query.set('before', before);
  const resource = useResource<TaskCenterPage>('/tasks/center?' + query, 3000);
  const list = resource.data?.items ?? [];
  const nextBefore = resource.data?.nextBefore;
  return (
    <>
      <PageHeader
        eyebrow="EXECUTION HISTORY"
        title="任务中心"
        description="查看执行流、命令和运维方案的运行进度。"
        action={
          <>
            {operations && (
              <a className="button secondary" href="#/operations/schedules">
                <Clock3 size={16} /> 定时运维
              </a>
            )}
            <RefreshButton onClick={resource.reload} />
          </>
        }
      />
      <ErrorBanner error={resource.error} retry={resource.reload} />
      <Section
        title="执行任务"
        action={
          <div className="search-input">
            <Search size={16} />
            <input
              aria-label="搜索任务"
              placeholder="搜索任务名称"
              value={search}
              maxLength={160}
              onChange={(event) => {
                setSearch(event.target.value);
                setCursors([]);
              }}
            />
          </div>
        }
      >
        <div className="filter-tabs">
          {[
            ['ALL', '全部任务'],
            ['ACTIVE', '执行中'],
            ['SUCCESS', '成功'],
            ['FAILED', '需要关注'],
          ].map(([value, label]) => (
            <button
              key={value}
              className={filter === value ? 'active' : ''}
              type="button"
              aria-pressed={filter === value}
              onClick={() => {
                setFilter(value);
                setCursors([]);
              }}
            >
              {label}
            </button>
          ))}
        </div>
        {resource.loading ? (
          <Loading />
        ) : list.length ? (
          <TaskTable tasks={list} />
        ) : resource.error ? null : filter === 'ALL' && !term && !before ? (
          <Empty
            icon={<ListTodo size={25} />}
            title="还没有执行任务"
            description="运行项目执行流、命令或运维方案后，可以在这里查看。"
            action={
              operations && (
                <a className="button primary" href="#/operations">
                  <Terminal size={16} />
                  打开运维中心
                </a>
              )
            }
          />
        ) : (
          <Empty
            title={before ? '没有更早的任务' : '没有匹配的任务'}
            description={before ? '返回较新一页查看。' : '可调整状态筛选或搜索关键词。'}
          />
        )}
        {(before || nextBefore) && (
          <nav className="task-center-pagination" aria-label="任务列表翻页">
            <button
              className="button secondary small"
              type="button"
              disabled={!before}
              onClick={() => setCursors((current) => current.slice(0, -1))}
            >
              较新一页
            </button>
            <span>第 {cursors.length + 1} 页</span>
            <button
              className="button secondary small"
              type="button"
              disabled={!nextBefore || resource.loading || Boolean(resource.error)}
              onClick={() => {
                if (nextBefore) setCursors((current) => [...current, nextBefore]);
              }}
            >
              更早一页
            </button>
          </nav>
        )}
      </Section>
    </>
  );
}

export function TaskPage({ id, user, search }: { id: string; user: User; search?: string }) {
  const task = useResource<Task>(`/tasks/${id}`, 2000, terminalExecution);
  if (task.loading || (task.data && task.data.id !== id)) return <Loading />;
  if (task.error || !task.data)
    return <ErrorBanner error={task.error || '找不到这个任务。'} retry={task.reload} />;
  if (task.data.type === 'NODE_ACTION')
    return <NodeTask task={task.data} user={user} search={search} reload={task.reload} key={id} />;
  return <StandardTaskPage key={id} id={id} user={user} search={search} task={task} />;
}
function StandardTaskPage({
  id,
  user,
  search,
  task,
}: {
  id: string;
  user: User;
  search?: string;
  task: ReturnType<typeof useResource<Task>>;
}) {
  const operations = useModule('operations'),
    delivery = useModule('delivery'),
    flows = useModule('flows'),
    containers = useModule('containers'),
    monitor = useModule('monitor');
  const done = task.data ? terminalExecution(task.data) : false;
  const interval = done ? 0 : 2000;
  const targets = useResource<TaskTarget[]>(`/tasks/${id}/targets`, interval);
  const logs = useTaskLogs(id, { interval });
  const steps = useResource<DeliveryTaskStep[]>(`/tasks/${id}/steps`, interval);
  const { reload: reloadTargets } = targets,
    { reload: reloadSteps } = steps;
  useEffect(() => {
    if (done) {
      void reloadTargets();
      void reloadSteps();
    }
  }, [done, reloadTargets, reloadSteps]);
  const logPanel = useRef<HTMLPreElement>(null);
  const logMarker = useRef<HTMLElement>(null);
  const [logSelection, setLogSelection] = useState<DeliveryLogSelection>();
  const [resultsOpen, setResultsOpen] = useState(true);
  const [wrapLogs, setWrapLogs] = useState(true);
  const selectedStepId = logSelection?.step.id;
  const selectedLogPresent =
    !!selectedStepId && logs.data.content.includes(`[node:${selectedStepId}] `);
  useEffect(() => {
    if (selectedLogPresent) logMarker.current?.scrollIntoView({ block: 'nearest' });
  }, [selectedStepId, selectedLogPresent]);
  const [confirmCancel, setConfirmCancel] = useState(false);
  const [confirmDelete, setConfirmDelete] = useState(false);
  const [retryTarget, setRetryTarget] = useState<TaskTarget>();
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  async function cancel() {
    setBusy(true);
    setError('');
    try {
      await post(`/tasks/${id}/cancel`);
      setConfirmCancel(false);
      await task.reload();
      await targets.reload();
    } catch (err) {
      setError(message(err));
    } finally {
      setBusy(false);
    }
  }
  async function retry() {
    if (!retryTarget) return;
    setBusy(true);
    setError('');
    try {
      const task = await post<Task>(`/tasks/${id}/targets/${retryTarget.id}/retry`, {
        confirmed: true,
      });
      navigate(`/tasks/${task.id}`);
    } catch (err) {
      setError(message(err));
    } finally {
      setBusy(false);
    }
  }
  async function remove() {
    setBusy(true);
    setError('');
    try {
      await api(`/tasks/${id}`, { method: 'DELETE' });
      navigate('/tasks');
    } catch (err) {
      setError(message(err));
    } finally {
      setBusy(false);
    }
  }
  if (task.loading) return <Loading />;
  if (!task.data)
    return <ErrorBanner error={task.error || '找不到这个任务。'} retry={task.reload} />;
  const value = task.data;
  const serverNames = new Map(
    targets.data?.map(({ serverId, serverName }) => [serverId, serverName]),
  );
  const scope = readDeliveryScope(new URLSearchParams(search));
  const deliveryScope = {
    serviceId: value.serviceId,
    environmentId: value.environmentId,
    origin: scope.origin,
    originQuery: scope.originQuery,
  };
  const returnToDelivery =
    delivery && value.projectId && deliveryTaskReturn(value.projectId, search);
  const flowHref =
    flows &&
    value.projectId &&
    value.flowRunId &&
    '#' +
      graphWorkbenchPath(value.projectId, {
        ...workspaceOrigin(scope.origin, scope.originQuery ?? undefined),
        serviceId: value.serviceId ?? undefined,
        environmentId: value.environmentId ?? undefined,
        pane: 'history',
        run: value.flowRunId,
        node: value.flowNodeId,
      });
  const canReuseCommand =
    value.canReuseCommand &&
    (user.role === 'ADMIN' || (user.role === 'OPERATOR' && value.createdBy === user.id));
  const analysis = value.result?.aiAnalysis;
  const failedPhase = analysis?.status === 'SUCCESS' && analysis.failedPhase;
  const nodeTypes = new Map(
    value.pipelineGraph?.nodes.map((node) => [`node:${node.id}`, node.type]),
  );
  const failedStep =
    failedPhase &&
    steps.data?.find(
      (step) =>
        (nodeTypes.get(step.key) ?? step.key.split(':')[0]) === failedPhase &&
        ['FAILED', 'TIMED_OUT', 'NEEDS_ATTENTION'].includes(step.status),
    );
  return (
    <>
      {monitor && <EventReturnLink executionId={id} />}
      {value.nodeSource && <SourceLink source={value.nodeSource} search={search} />}
      <a
        href={
          returnToDelivery
            ? '#' + returnToDelivery
            : flows && value.type === 'PIPELINE' && value.projectId && !flowHref
              ? '#' + `/projects/${value.projectId}/execution-graph?pane=history`
              : '#/tasks'
        }
        className="back-link"
      >
        <ArrowLeft size={14} />
        {returnToDelivery
          ? '返回交付记录'
          : flows && value.type === 'PIPELINE' && value.projectId && !flowHref
            ? '返回项目执行记录'
            : '返回任务中心'}
      </a>
      <PageHeader
        eyebrow="TASK DETAILS"
        title={value.name}
        description={`任务 ID · ${id}`}
        action={
          <>
            {value.approvalStatus === 'PENDING' ? (
              <span className="tag">待审批</span>
            ) : (
              <Status value={value.status} />
            )}
            {flowHref && (
              <a className="button secondary" href={flowHref}>
                查看执行流运行
              </a>
            )}
            {value.sourceTaskId && (
              <a className="button secondary" href={'#/tasks/' + value.sourceTaskId}>
                查看来源任务
              </a>
            )}
            {operations && value.type === 'COMMAND' && !flowHref && (
              <a
                className="button secondary"
                href={
                  canReuseCommand
                    ? `#/operations/tasks?reuse=${encodeURIComponent(id)}`
                    : value.interactive
                      ? '#/operations/commands'
                      : '#/operations/tasks'
                }
              >
                {canReuseCommand ? '沿用目标和命令' : '返回运维命令'}
              </a>
            )}
            {containers && value.type === 'APP_TRANSFER' && user.role !== 'VIEWER' && (
              <a className="button secondary" href={'#/images/app-transfers?taskId=' + id}>
                查看逐卷迁移结果
              </a>
            )}
            {operations && value.type === 'OPERATION_PLAN' && (
              <a className="button secondary" href="#/operations/plans">
                查看运维方案
              </a>
            )}
            <RefreshButton
              onClick={() =>
                void Promise.all([task.reload(), targets.reload(), steps.reload(), logs.reload()])
              }
            />
            {activeTask(value.status) && user.role !== 'VIEWER' && (
              <button
                className="button secondary"
                onClick={() => {
                  setError('');
                  setConfirmCancel(true);
                }}
                disabled={value.status === 'CANCEL_REQUESTED'}
              >
                <Square size={14} />
                取消任务
              </button>
            )}
            {value.canDelete &&
              (user.role === 'ADMIN' ||
                (user.role === 'OPERATOR' && value.createdBy === user.id)) && (
                <DeleteIconButton
                  label="删除任务记录"
                  onClick={() => {
                    setError('');
                    setConfirmDelete(true);
                  }}
                />
              )}
          </>
        }
      />
      <ErrorBanner error={task.error} retry={task.reload} />
      <div className="task-meta">
        <span>
          <Clock3 size={16} />
          创建于 {formatTime(value.createdAt)}
        </span>
        <span>开始 {formatTime(value.startedAt)}</span>
        <span>完成 {formatTime(value.finishedAt)}</span>
        <span className="tag">{taskTypeLabel(value)}</span>
        {value.type === 'PIPELINE' && (
          <>
            {(value.executionMode !== 'DEPLOY_ARTIFACT' || value.sourceBuildTaskId) && (
              <a
                className="text-link"
                href={
                  value.projectId
                    ? '#' +
                      deliveryPath(value.projectId, 'artifacts', {
                        ...deliveryScope,
                        taskId: value.sourceBuildTaskId || value.id,
                      })
                    : '#/artifacts'
                }
              >
                构建产物 →
              </a>
            )}
            {value.executionMode !== 'BUILD_ONLY' && (
              <a
                className="text-link"
                href={
                  value.projectId
                    ? '#' +
                      deliveryPath(value.projectId, 'deployments', {
                        ...deliveryScope,
                        taskId: value.deploymentTaskId || value.id,
                      })
                    : '#/deployments'
                }
              >
                部署记录 →
              </a>
            )}
          </>
        )}
        {value.sourceBuildTaskId && (
          <a className="text-link" href={`#/tasks/${value.sourceBuildTaskId}`}>
            来源构建任务 →
          </a>
        )}
        {value.deploymentTaskId && (
          <a className="text-link" href={`#/tasks/${value.deploymentTaskId}`}>
            关联部署任务 →
          </a>
        )}
      </div>
      {value.approvalStatus === 'PENDING' && (
        <p className="field-note">
          此发布在管理员批准后开始执行。
          {user.role === 'ADMIN' && (
            <a
              className="text-link"
              href={
                value.projectId
                  ? '#' +
                    deliveryPath(value.projectId, 'approvals', {
                      ...deliveryScope,
                      recordId: value.id,
                    })
                  : '#/deployments'
              }
            >
              查看待审批发布 →
            </a>
          )}
        </p>
      )}
      {(value.errorSummary || value.errorMessage) && (
        <ErrorBanner error={value.errorSummary || value.errorMessage} />
      )}
      {value.imageOperation && (
        <Section title="镜像操作" body="compact">
          {value.imageOperation.archive ? (
            <ImageArchivePreview archive={value.imageOperation.archive} />
          ) : (
            <span className="mono">{value.imageOperation.reference}</span>
          )}
          {value.imageOperation.directory && (
            <p>
              保存目录 · <code>{value.imageOperation.directory}</code>
            </p>
          )}
          {value.status === 'SUCCESS' &&
            (user.role === 'ADMIN' || (user.role === 'OPERATOR' && value.createdBy === user.id)) &&
            value.imageOperation.destination === 'DOWNLOAD' &&
            value.imageOperation.downloadUrl && (
              <p>
                <a
                  className="button secondary small"
                  download
                  href={value.imageOperation.downloadUrl}
                >
                  下载镜像压缩包
                </a>
              </p>
            )}
        </Section>
      )}
      {value.deploymentSkippedReason && (
        <p className="field-note">已跳过部署 · {value.deploymentSkippedReason}</p>
      )}
      {value.pipelineGraph && (
        <Suspense fallback={<Loading />}>
          <DeliveryTaskStages
            key={scope.serverId ?? ''}
            task={value}
            graph={value.pipelineGraph}
            targets={targets.data ?? []}
            initialServerId={scope.serverId}
            steps={steps.data}
            stepsError={steps.error}
            retrySteps={steps.reload}
            selectedStepId={selectedStepId}
            onLog={(selection) => {
              setLogSelection(selection);
              logPanel.current?.focus();
              if (selectedStepId === selection.step.id)
                logMarker.current?.scrollIntoView({ block: 'nearest' });
            }}
          />
        </Suspense>
      )}
      {value.pipelineRunId && value.executionMode !== 'DEPLOY_ARTIFACT' && (
        <RunArtifacts
          key={value.pipelineRunId}
          runId={value.pipelineRunId}
          polling={activeTask(value.status)}
        />
      )}
      {analysis && (
        <Section title="AI 构建分析" subtitle="根据任务状态、执行阶段和退出码生成">
          {analysis.status === 'UNAVAILABLE' ? (
            <p className="field-note">AI 分析暂不可用。可查看下方的执行结果和日志。</p>
          ) : (
            <>
              <p>{analysis.summary}</p>
              {failedStep && <p className="field-note">失败阶段 · {failedStep.name}</p>}
              {analysis.nextActions.length > 0 && (
                <ul>
                  {analysis.nextActions.map((action, index) => (
                    <li key={index}>{action}</li>
                  ))}
                </ul>
              )}
            </>
          )}
        </Section>
      )}
      {value.interactive &&
        activeTask(value.status) &&
        (user.role === 'ADMIN' || (user.role === 'OPERATOR' && value.createdBy === user.id)) && (
          <InteractiveCommandInput key={id} taskId={id} targets={targets.data ?? []} />
        )}
      {(value.type === 'COMMAND' || value.type === 'OPERATION_PLAN') &&
        targets.data &&
        targets.data.length > 1 && (
          <BatchOutcomes
            key={id}
            user={user}
            task={value}
            targets={targets.data}
            steps={steps.data ?? []}
          />
        )}
      <BatchList rows={value.nodeBatches} />
      <div className="task-layout">
        {value.type === 'CONFIG_FILE' ? (
          <ConfigFileTask
            key={id + ':' + done}
            taskId={id}
            done={done}
            canOperate={
              user.role === 'ADMIN' || (user.role === 'OPERATOR' && value.createdBy === user.id)
            }
          />
        ) : (
          <Section
            title="目标执行结果"
            subtitle={targets.data ? `共 ${targets.data.length} 台服务器` : undefined}
            action={
              <button
                type="button"
                className="button small secondary"
                aria-controls="task-target-results"
                aria-expanded={resultsOpen}
                onClick={() => setResultsOpen(!resultsOpen)}
              >
                {resultsOpen ? '收起结果' : '展开结果'}
              </button>
            }
          >
            <div id="task-target-results" hidden={!resultsOpen}>
              <ErrorBanner error={targets.error} />
              {targets.loading ? (
                <Loading />
              ) : !targets.data?.length ? (
                <p className="mini-empty">当前任务没有远程目标。</p>
              ) : (
                <div className="target-results">
                  {targets.data?.map((target, index) => (
                    <div key={target.id} className="target-result">
                      <div className="target-result-main">
                        <span className="resource-avatar">
                          <ServerIcon size={18} />
                        </span>
                        <div>
                          <strong>
                            {value.nodeBatches?.length ? index + 1 + ' · ' : ''}
                            {target.serverName}
                          </strong>
                          <small>{target.host}</small>
                        </div>
                        <Status value={target.status} />
                      </div>
                      {target.exitCode != null && (
                        <p>
                          退出码 <code>{target.exitCode}</code>
                        </p>
                      )}
                      {target.errorSummary && <p className="error-text">{target.errorSummary}</p>}
                      {operations && user.role !== 'VIEWER' && target.canRetry && (
                        <button
                          className="text-button"
                          onClick={() => {
                            setError('');
                            setRetryTarget(target);
                          }}
                        >
                          <RotateCcw size={14} />
                          重试此目标
                        </button>
                      )}
                    </div>
                  ))}
                </div>
              )}
            </div>
          </Section>
        )}
        <Section
          title="执行日志"
          subtitle={activeTask(value.status) ? '每 2 秒同步任务日志' : '查看保存的任务执行日志'}
          action={
            <div className="row-actions">
              <button
                type="button"
                className="button small secondary"
                aria-pressed={wrapLogs}
                onClick={() => setWrapLogs(!wrapLogs)}
              >
                自动换行
              </button>
              <RefreshButton onClick={logs.reload} />
            </div>
          }
          className="logs-panel"
        >
          <ErrorBanner error={logs.error} />
          {logSelection && (
            <p className="delivery-task-log-selection" id="delivery-log-selection" role="status">
              选中节点 · {logSelection.targetName} / {logSelection.step.name}
              {' · '}
              {selectedLogPresent ? '已定位到节点开始处' : '查看当前保留的任务日志'}
            </p>
          )}
          <pre
            className={`task-logs${wrapLogs ? '' : ' task-logs-nowrap'}`}
            aria-label="执行日志"
            aria-describedby={logSelection ? 'delivery-log-selection' : undefined}
            ref={logPanel}
            tabIndex={0}
          >
            {logs.data.content
              ? value.pipelineGraph
                ? renderTaskLog(logs.data.content, steps.data, selectedStepId, logMarker)
                : value.interactive
                  ? logs.data.content.replace(
                      /\[([a-f0-9-]{36})\] /gi,
                      (label, serverId: string) =>
                        serverNames.has(serverId) ? `[${serverNames.get(serverId)}] ` : label,
                    )
                  : logs.data.content
              : activeTask(value.status)
                ? '等待 Worker 输出日志…'
                : '这个任务暂无日志。'}
          </pre>
        </Section>
      </div>
      {steps.data && steps.data.length > 0 && (
        <Section title="步骤执行记录" subtitle="每个目标独立追踪步骤状态与退出码">
          <ErrorBanner error={steps.error} />
          <div className="table-scroll">
            <table>
              <thead>
                <tr>
                  <th>执行位置</th>
                  <th>步骤</th>
                  <th>状态</th>
                  <th>退出码</th>
                </tr>
              </thead>
              <tbody>
                {steps.data.map((step) => (
                  <tr
                    key={step.id}
                    className={
                      selectedStepId === step.id ? 'delivery-task-selected-step' : undefined
                    }
                  >
                    <td>
                      {step.serverId === 'manager' ||
                      (step.key.startsWith('node:') &&
                        value.deliveryStage === 'BUILD' &&
                        value.pipelineGraph?.buildLocation === 'MANAGER')
                        ? '管理端'
                        : targets.data?.find((t) => t.serverId === step.serverId)?.serverName ||
                          step.serverId}
                    </td>
                    <td>
                      {step.order + 1}. {step.name}
                    </td>
                    <td>
                      <Status value={step.status} />
                    </td>
                    <td className="mono">{step.exitCode ?? '—'}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        </Section>
      )}
      {logs.data.truncated && (
        <p className="field-note">
          界面保留最新约 200 万字符日志；完整日志保存在服务端，支持按字节偏移读取。
        </p>
      )}
      {value.status === 'NEEDS_ATTENTION' && (
        <div className="info-strip">
          <ShieldCheck size={18} />
          <p>任务执行曾中断，远程操作可能已经生效。请先检查目标服务器，再决定是否重新提交命令。</p>
        </div>
      )}
      {confirmDelete && (
        <Confirm
          title="删除任务记录？"
          description={`「${value.name}」的任务日志及各服务器的输出将一并删除。`}
          label="确认删除"
          destructive
          busy={busy}
          error={error}
          onClose={() => !busy && setConfirmDelete(false)}
          onConfirm={remove}
        />
      )}
      {confirmCancel && (
        <Confirm
          title="请求取消任务？"
          description="平台会停止后续目标并尝试终止正在执行的 SSH 命令。已完成的远程操作不会撤销。"
          onClose={() => setConfirmCancel(false)}
          onConfirm={cancel}
          busy={busy}
          error={error}
          label="确认取消"
        />
      )}
      {operations && retryTarget && (
        <Confirm
          title="重试此目标"
          description={`将在 ${retryTarget.serverName}（${retryTarget.host}）上使用原任务配置重新执行。请先检查该目标是否已产生需要保留的变更。`}
          onClose={() => !busy && setRetryTarget(undefined)}
          onConfirm={retry}
          busy={busy}
          error={error}
          label="确认重试"
        />
      )}
    </>
  );
}
