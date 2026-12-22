import { BatchList } from './BatchList';
import { useModule } from '../../modules';
import { graphWorkbenchPath } from '../execution-graph/graph-workbench-context';
import { useState, useEffect } from 'react';
import { ArrowLeft, Check, Clock3, TriangleAlert, X } from 'lucide-react';
import { api, formatTime, message, navigate, post } from '../../api';
import {
  Confirm,
  ErrorBanner,
  Field,
  Form,
  Modal,
  PageHeader,
  RefreshButton,
  Section,
  Status,
} from '../../components';
import type { Task, User, NodeOutcome } from '../../models';
import { ActionButton } from './NodeActions';
import { SourceLink, policyText } from './ActionReview';
import './nodes.css';

const labels = {
  PENDING: '排队中',
  DISPATCHING: '正在发送',
  ACCEPTED: '等待回执',
  SUCCESS: '成功',
  FAILED: '失败',
  CANCELLED: '已取消',
  NEEDS_ATTENTION: '待核实',
};
const evidence = { APPLIED: '已采纳', CONFLICT: '与原结果矛盾', LATE: '迟到，未改变结论' };

function TargetStatus({ row }: { row: NodeOutcome }) {
  const Icon =
    row.status === 'SUCCESS'
      ? Check
      : row.status === 'NEEDS_ATTENTION'
        ? TriangleAlert
        : ['FAILED', 'CANCELLED'].includes(row.status)
          ? X
          : Clock3;
  return (
    <span className={'node-outcome ' + row.status}>
      <Icon size={14} aria-hidden />
      {labels[row.status]}
    </span>
  );
}
function RecordDetails({ row: r }: { row: NodeOutcome }) {
  return (
    <details className="node-evidence">
      <summary>操作记录 · {r.receipts.length} 条回执</summary>
      <dl className="node-properties">
        <div>
          <dt>操作 ID</dt>
          <dd>{r.operationId}</dd>
        </div>
        <div>
          <dt>节点 ID</dt>
          <dd>{r.nodeId}</dd>
        </div>
        <div>
          <dt>排队时间</dt>
          <dd>{formatTime(r.queuedAt)}</dd>
        </div>
        {r.protocol && (
          <div>
            <dt>发送线路</dt>
            <dd>{r.protocol}</dd>
          </div>
        )}
        {r.transportAckedAt && (
          <div>
            <dt>传输确认</dt>
            <dd>{formatTime(r.transportAckedAt)}</dd>
          </div>
        )}
        {r.deadlineAt && (
          <div>
            <dt>回执截止</dt>
            <dd>{formatTime(r.deadlineAt)}</dd>
          </div>
        )}
        {Object.entries(r.result ?? {}).map(([k, v]) => (
          <div key={k}>
            <dt>{k}</dt>
            <dd>{String(v)}</dd>
          </div>
        ))}
      </dl>
      {r.receipts.map((receipt, i) => (
        <p key={i}>
          {formatTime(receipt.receivedAt)} · {labels[receipt.outcome]} ·{' '}
          {evidence[receipt.disposition]}
        </p>
      ))}
    </details>
  );
}

export function NodeTask({
  task,
  user,
  reload,
  search,
}: {
  task: Task;
  user: User;
  reload: () => Promise<void>;
  search?: string;
}) {
  const actions = useModule('actions'),
    flows = useModule('flows'),
    nodes = useModule('nodes');
  const [checked, setChecked] = useState<string[]>([]);
  const [dialog, setDialog] = useState<'cancel' | 'delete' | NodeOutcome>();
  const [error, setError] = useState('');
  const [busy, setBusy] = useState(false);
  const a = task.nodeAction;
  const rows = task.nodeTargets ?? [];
  const flow = a?.source.flow;
  const op = new URLSearchParams(search).get('operation');
  useEffect(() => {
    if (!op) return;
    const item = document.getElementById('op-' + op);
    if (!item) return;
    const panel = item.querySelector('details');
    if (panel) panel.open = true;
    item.scrollIntoView({ block: 'center' });
  }, [op]);
  if (!a) return <ErrorBanner error="节点任务快照不可用" retry={reload} />;
  const retry = rows
    .filter((r) => r.canRetry && r.status === 'FAILED' && checked.includes(r.nodeId))
    .map((r) => r.nodeId);
  const counts = Object.keys(labels)
    .map((s) => ({
      status: s as NodeOutcome['status'],
      count: rows.filter((r) => r.status === s).length,
    }))
    .filter((v) => v.count);
  function close() {
    setDialog(undefined);
    setError('');
  }
  async function apply(body?: FormData) {
    if (!dialog || busy) return;
    setBusy(true);
    setError('');
    try {
      const path = '/tasks/' + task.id;
      if (dialog === 'delete') {
        await api(path, { method: 'DELETE' });
        navigate('/tasks');
        return;
      }
      if (dialog === 'cancel') await post(path + '/cancel');
      else if (body)
        await post('/node-actions/' + dialog.operationId + '/resolve', {
          outcome: body.get('outcome'),
          note: body.get('note'),
        });
      close();
      await reload();
    } catch (e) {
      setError(message(e));
    } finally {
      setBusy(false);
    }
  }
  return (
    <div className="nodes node-task">
      <div className="node-line">
        <a className="back-link" href="#/tasks">
          <ArrowLeft size={14} />
          返回任务中心
        </a>
        {nodes && <SourceLink source={a.source} search={search} />}
        {flows && flow && (
          <a
            className="text-link"
            href={
              '#' +
              graphWorkbenchPath(flow.projectId, {
                pane: 'history',
                run: flow.runId,
                node: flow.nodeId,
              })
            }
          >
            返回发起步骤 · v{flow.version} · 第 {flow.iteration} 次
          </a>
        )}
      </div>
      <PageHeader
        eyebrow="节点动作"
        title={task.name}
        description={'任务 ID · ' + task.id}
        action={
          <>
            <Status value={task.status} />
            <RefreshButton onClick={() => void reload()} />
            {task.canCancel && (
              <button className="button secondary" onClick={() => setDialog('cancel')}>
                取消任务
              </button>
            )}
            {task.canDelete && user.role === 'ADMIN' && (
              <button className="text-button" onClick={() => setDialog('delete')}>
                删除任务
              </button>
            )}
          </>
        }
      />
      <Section
        title={a.name + ' · v' + a.capability.version}
        subtitle={policyText(a.policy)}
        action={
          task.sourceTaskId && (
            <a className="text-link" href={'#/tasks/' + task.sourceTaskId}>
              查看来源任务
            </a>
          )
        }
      >
        <div className="node-task-summary">
          <div className="node-line">
            <strong>
              {task.sourceTaskId ? '指定目标重试 · ' : ''}
              {a.source.dynamic
                ? '动态群控'
                : a.source.kind === 'GROUP'
                  ? '原节点组'
                  : '原节点'} · {a.source.name}
              {a.source.dynamic && (
                <>
                  {' '}
                  · {a.source.dynamic.typeId} · {a.source.dynamic.tags?.join('、') || '不限标签'}
                </>
              )}
            </strong>
            <span>提交于 {formatTime(task.createdAt)}</span>
          </div>
          <div className="node-actions" aria-live="polite">
            {counts.map((v) => (
              <span className={'node-outcome ' + v.status} key={v.status}>
                {labels[v.status]} {v.count}
              </span>
            ))}
          </div>
          {task.errorSummary && <span className="node-blocked">{task.errorSummary}</span>}
          {task.status === 'NEEDS_ATTENTION' && (
            <div className="node-action-warning">
              已发送的指令可能已经生效。请管理员先核实现场状态，确认失败后再重试。
            </div>
          )}
        </div>
      </Section>
      <Section
        title={'逐节点结果 · ' + rows.length}
        subtitle={
          actions && rows.some((r) => r.canRetry)
            ? '勾选需要重试的失败目标，核对范围后提交新任务。'
            : '按任务提交时的目标顺序显示。'
        }
        action={
          actions &&
          (!flow || flows) &&
          user.role !== 'VIEWER' && (
            <ActionButton
              name={task.name}
              base={
                flow
                  ? '/projects/' + flow.projectId + '/resources/grants/' + flow.grantId + '/actions'
                  : undefined
              }
              target={{ sourceTaskId: task.id, nodeIds: retry }}
            />
          )
        }
      >
        <BatchList rows={task.nodeBatches} />
        {rows.map((r, index) => (
          <article
            id={'op-' + r.operationId}
            className="node-result"
            aria-label={r.nodeName}
            key={r.operationId}
          >
            <div className="node-line">
              <div className="node-actions">
                <TargetStatus row={r} />
                <strong>
                  {task.nodeBatches?.length ? index + 1 + ' · ' : ''}
                  {r.nodeName}
                </strong>
                <span>
                  {r.typeId} · v{r.typeVersion}
                </span>
              </div>
              {actions && (!flow || flows) && r.canRetry && r.status === 'FAILED' && (
                <label className="node-retry">
                  <input
                    type="checkbox"
                    checked={checked.includes(r.nodeId)}
                    onChange={(e) =>
                      setChecked(
                        e.target.checked
                          ? [...checked, r.nodeId]
                          : checked.filter((id) => id !== r.nodeId),
                      )
                    }
                  />
                  重试 {r.nodeName}
                </label>
              )}
              {r.retryTaskId && (
                <a className="text-link" href={'#/tasks/' + r.retryTaskId}>
                  查看重试任务
                </a>
              )}
              {actions &&
                r.status === 'NEEDS_ATTENTION' &&
                task.status === 'NEEDS_ATTENTION' &&
                user.role === 'ADMIN' && (
                  <button className="button secondary small" onClick={() => setDialog(r)}>
                    核实结果
                  </button>
                )}
            </div>
            <div className="node-actions">
              <span>{r.sentAt ? '发送于 ' + formatTime(r.sentAt) : '尚未发送'}</span>
              {r.transportAckedAt && r.status === 'DISPATCHING' && (
                <span>线路已确认，等待设备回执</span>
              )}
              {r.progress != null && <span>设备进度 {r.progress}%</span>}
              {r.finishedAt && <span>结束于 {formatTime(r.finishedAt)}</span>}
              {r.errorSummary && <span className="node-blocked">{r.errorSummary}</span>}
            </div>
            {r.status === 'FAILED' &&
              r.receipts.some(
                (e) => e.outcome === 'SUCCESS' && (!r.resolvedAt || e.receivedAt > r.resolvedAt),
              ) && (
                <div className="node-action-warning">
                  收到与失败结论不一致的成功回执，请先核对实际状态。已阻止从此记录重试。
                </div>
              )}
            {r.resolution && (
              <div className="node-note">
                已人工核实 · {labels[r.status]} · {formatTime(r.resolvedAt)} · {r.resolution}
              </div>
            )}
            <RecordDetails row={r} />
          </article>
        ))}
      </Section>
      {dialog && typeof dialog === 'string' && (
        <Confirm
          title={dialog === 'cancel' ? '取消设备任务' : '删除任务记录'}
          label={dialog === 'cancel' ? '确认取消' : '删除任务'}
          description={
            dialog === 'cancel'
              ? '将停止未发送的操作。已发送的指令无法撤回，结果不明的节点需要核实。'
              : '删除后任务中心将隐藏这条记录，不能再从它发起重试。'
          }
          busy={busy}
          error={error}
          destructive
          onClose={close}
          onConfirm={() => void apply()}
        />
      )}
      {actions && dialog && typeof dialog !== 'string' && (
        <Modal
          title={'核实结果 · ' + dialog.nodeName}
          description="请先查看实际设备状态与回执。结论和说明会作为操作记录保留。"
          onClose={close}
          busy={busy}
        >
          <Form
            busy={busy}
            error={error}
            onCancel={close}
            submit="记录核实结果"
            onSubmit={(e) => {
              e.preventDefault();
              void apply(new FormData(e.currentTarget));
            }}
          >
            <Field label="实际结果" required>
              <select name="outcome" defaultValue="" required>
                <option value="">请选择</option>
                <option value="SUCCESS">操作成功</option>
                <option value="FAILED">操作失败</option>
              </select>
            </Field>
            <Field label="核实说明" required hint="请记录核实依据，勿填写凭据。">
              <textarea name="note" required maxLength={500} rows={3} />
            </Field>
          </Form>
        </Modal>
      )}
    </div>
  );
}
