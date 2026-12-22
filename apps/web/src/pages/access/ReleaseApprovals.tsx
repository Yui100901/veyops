import { TeamRunDialog } from './TeamHistory';
import { DeploymentOutcome, type DeploymentResult, type Recovery } from './DeploymentOutcome';
import { ParameterReceipt } from '../execution-graph/EntryParameters';
import type { RuntimeInput } from '../execution-graph/simplified-flow';
import { useState } from 'react';
import { formatTime, message, post, useResource } from '../../api';
import { ErrorBanner, Field, Loading, Modal, RefreshButton, Section } from '../../components';

const labels = {
  PENDING: '待审批',
  BLOCKED: '暂无可用审批人',
  APPROVED: '待执行',
  REJECTED: '已驳回',
  WITHDRAWN: '已撤回',
  EXPIRED: '已过期',
  EXECUTED: '已提交运行',
  STALE: '已失效',
};
export type DeploymentBaseline = {
  revision: number;
  applied?: string;
  lastRun?: string;
  verified?: string;
};
export function Baseline({ value }: { value: DeploymentBaseline }) {
  return (
    <span>
      变更序号 {value.revision} ·{' '}
      {value.applied
        ? '当前部署运行 ' + value.applied
        : value.revision === 0
          ? '首次纳管，请先核对实际目标'
          : '暂无已确认的写入记录'}
      {value.verified && <small className="cell-sub">最近验证通过 · {value.verified}</small>}
    </span>
  );
}
type Approval = {
  operation?: {
    operationId: string;
    revision: number;
    callerFlowId?: string;
    parentRunId?: string;
  };
  scene?: { id: string; name: string; revision: number };
  flowId: string;
  serverId: string;
  result?: DeploymentResult;
  environmentId: string;
  baseline?: DeploymentBaseline;
  staleReason?: string;
  blockedReason?: string;
  handledByMe?: boolean;
  changedByRun?: string;
  runtimeInputs?: RuntimeInput[];
  artifactFingerprints?: string[];
  id: string;
  environmentName: string;
  projectName: string;
  flowName: string;
  serverName: string;
  version: number;
  configurationHash: string;
  steps: string[];
  artifactIds?: string[];
  commitShas?: string[];
  requesterId: string;
  requesterName: string;
  createdAt: number;
  expiresAt: number;
  status: keyof typeof labels;
  reason: string;
  comment?: string;
  reviewerName?: string;
  reviewedAt?: number;
  runId?: string;
  canReadRun?: boolean;
  canReview: boolean;
  canExecute: boolean;
  canWithdraw: boolean;
};

type Decision = 'APPROVE' | 'REJECT' | 'withdraw' | 'execute';

export function ReleaseApprovals({
  userId,
  onChange,
  onReapply,
}: {
  userId: string;
  onChange: () => void;
  onReapply: (id: string, recovery?: Recovery) => void;
}) {
  const approvals = useResource<{ items: Approval[] }>('/access/approvals', 30000);
  const [tab, setTab] = useState('mine');
  const [opened, setOpened] = useState('');
  const [notice, setNotice] = useState('');
  const rows = approvals.error ? [] : (approvals.data?.items ?? []);
  const review = rows.filter((row) => row.canReview && row.requesterId !== userId);
  const mine = rows.filter((row) => row.requesterId === userId);
  const tabs = [
    { key: 'mine', title: '我的申请', items: mine },
    { key: 'review', title: '待我审批', items: review },
    { key: 'handled', title: '我已处理', items: rows.filter((row) => row.handledByMe) },
    { key: 'all', title: '全部记录', items: rows },
  ];
  const current = tabs.find((t) => t.key === tab) ?? tabs[0];
  const active = rows.find((row) => row.id === opened);
  return (
    <Section
      title="发布审批"
      subtitle="通过审批后须由申请人确认执行。审批单自申请起 24 小时内有效。"
      action={<RefreshButton onClick={approvals.reload} />}
    >
      <div className="access-tabs" role="group" aria-label="发布审批筛选">
        {tabs.map((item) => (
          <button
            key={item.key}
            className="button secondary"
            aria-pressed={item.key === current.key}
            onClick={() => {
              setTab(item.key);
              setNotice('');
            }}
          >
            {item.title} · {item.items.length}
          </button>
        ))}
      </div>
      <ErrorBanner error={approvals.error} retry={approvals.reload} />
      {notice && (
        <p role="status" className="success-notice">
          {notice}
        </p>
      )}
      {approvals.loading ? (
        <Loading />
      ) : current.items.length === 0 ? (
        <p>暂无相关申请。</p>
      ) : (
        <div className="table-scroll">
          <table>
            <thead>
              <tr>
                <th>项目 / 环境</th>
                <th>入口及目标</th>
                <th>申请人</th>
                <th>状态</th>
                <th>操作</th>
              </tr>
            </thead>
            <tbody>
              {current.items.map((row) => (
                <tr key={row.id}>
                  <td>
                    {row.projectName} / {row.environmentName}
                  </td>
                  <td>
                    {row.flowName} · v{row.version}
                    <small className="cell-sub">{row.serverName}</small>
                  </td>
                  <td>
                    {row.requesterName}
                    <small className="cell-sub">{formatTime(row.createdAt)}</small>
                  </td>
                  <td>
                    {labels[row.status]}
                    {row.result && <DeploymentOutcome result={row.result} compact />}
                    {row.staleReason && <small className="cell-sub">{row.staleReason}</small>}
                    {row.blockedReason && <small className="cell-sub">{row.blockedReason}</small>}
                  </td>
                  <td>
                    <button
                      className="text-button"
                      onClick={() => {
                        setNotice('');
                        setOpened(row.id);
                      }}
                    >
                      {row.canReview && row.requesterId !== userId
                        ? '审阅申请'
                        : row.canExecute && row.requesterId === userId
                          ? '查看并执行'
                          : '查看详情'}
                    </button>
                    {row.result?.recoverable && row.requesterId === userId && (
                      <button
                        className="text-button"
                        onClick={() =>
                          onReapply(row.environmentId, {
                            flowId: row.flowId,
                            serverId: row.serverId,
                          })
                        }
                      >
                        预览回滚
                      </button>
                    )}
                    {row.status === 'STALE' && row.requesterId === userId && (
                      <button className="text-button" onClick={() => onReapply(row.environmentId)}>
                        重新申请
                      </button>
                    )}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
      {active && (
        <ApprovalDialog
          key={active.id}
          item={active}
          own={active.requesterId === userId}
          onClose={() => setOpened('')}
          onRefresh={approvals.reload}
          onComplete={(text) => {
            setOpened('');
            setNotice(text);
            void approvals.reload();
            onChange();
          }}
        />
      )}
    </Section>
  );
}

function ApprovalDialog({
  item,
  own,
  onClose,
  onComplete,
  onRefresh,
}: {
  item: Approval;
  own: boolean;
  onClose: () => void;
  onComplete: (text: string) => void;
  onRefresh: () => void;
}) {
  const [history, setHistory] = useState(false);
  const [comment, setComment] = useState('');
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  const [confirmed, setConfirmed] = useState(false);
  const review = item.canReview && !own && item.status === 'PENDING';
  const execute = item.canExecute && own && item.status === 'APPROVED';

  async function act(decision: Decision) {
    if (busy) return;
    const deciding = decision === 'APPROVE' || decision === 'REJECT';
    if (deciding && (!review || (decision === 'REJECT' && !comment.trim()))) return;
    if (decision === 'execute' && (!execute || !confirmed)) return;
    if (decision === 'withdraw' && (!own || !item.canWithdraw)) return;
    setBusy(true);
    setError('');
    try {
      const path =
        '/access/approvals/' +
        encodeURIComponent(item.id) +
        '/' +
        (deciding ? 'decision' : decision);
      const result = await post<{ runId?: string }>(
        path,
        deciding ? { decision, comment: comment.trim() } : {},
      );
      onComplete(
        {
          APPROVE: '已通过申请，等待申请人确认执行。',
          REJECT: '已驳回申请。',
          withdraw: '已撤回申请。',
          execute: `已提交运行 ${result?.runId ?? ''}，请在运行记录中核对结果。`,
        }[decision],
      );
    } catch (err) {
      setError(message(err));
      onRefresh();
    } finally {
      setBusy(false);
    }
  }

  return (
    <Modal
      wide
      title={'发布申请 · ' + labels[item.status]}
      description={item.projectName + ' / ' + item.environmentName}
      onClose={onClose}
      busy={busy}
    >
      <div className="form-body">
        <dl className="access-approval-details">
          <dt>申请人</dt>
          <dd>
            {item.requesterName} · {formatTime(item.createdAt)}
          </dd>
          <dt>申请单号</dt>
          <dd>{item.id}</dd>
          <dt>到期时间</dt>
          <dd>{formatTime(item.expiresAt)}</dd>
          <dt>执行入口</dt>
          <dd>
            {item.flowName} · v{item.version}
          </dd>
          <dt>发布目标</dt>
          <dd>{item.serverName}</dd>
          {item.baseline && (
            <>
              <dt>申请时部署基线</dt>
              <dd>
                <Baseline value={item.baseline} />
              </dd>
            </>
          )}
          {item.blockedReason && (
            <>
              <dt>阻塞原因</dt>
              <dd>
                {item.blockedReason}
                {own && '可撤回申请。若审批策略已变更，请重新预览并申请。'}
              </dd>
            </>
          )}
          {item.staleReason && (
            <>
              <dt>失效原因</dt>
              <dd>
                {item.staleReason}
                {item.changedByRun && (
                  <small className="cell-sub">关联运行 · {item.changedByRun}</small>
                )}
              </dd>
            </>
          )}
          {!!item.artifactFingerprints?.length && (
            <>
              <dt>目标产物指纹</dt>
              <dd>{item.artifactFingerprints.join('、')}</dd>
            </>
          )}
          {!!item.runtimeInputs?.length && (
            <>
              <dt>运行输入</dt>
              <dd>
                <ParameterReceipt inputs={item.runtimeInputs} />
              </dd>
            </>
          )}
          <dt>变更说明</dt>
          <dd>{item.reason}</dd>
          {item.operation && (
            <div>
              <strong>项目操作 · 修订 {item.operation.revision}</strong>
              <p>{item.operation.operationId}</p>
              {item.operation.parentRunId && (
                <p>
                  来源入口 {item.operation.callerFlowId} · 父运行 {item.operation.parentRunId}
                </p>
              )}
            </div>
          )}
          {item.scene && (
            <>
              <dt>场景实例</dt>
              <dd>
                {item.scene.name} · {item.scene.id} · 绑定修订 {item.scene.revision}
              </dd>
            </>
          )}
          <dt>执行步骤</dt>
          <dd>{item.steps.join(' → ') || '无'}</dd>
          {!!item.artifactIds?.length && (
            <>
              <dt>产物 ID</dt>
              <dd>{item.artifactIds.join('、')}</dd>
            </>
          )}
          {!!item.commitShas?.length && (
            <>
              <dt>提交 SHA</dt>
              <dd>{item.commitShas.join('、')}</dd>
            </>
          )}
          <dt>配置摘要</dt>
          <dd>
            <code>{item.configurationHash}</code>
          </dd>
          {item.reviewerName && (
            <>
              <dt>审批人</dt>
              <dd>
                {item.reviewerName} · {formatTime(item.reviewedAt)}
              </dd>
            </>
          )}
          {item.comment && (
            <>
              <dt>审批意见</dt>
              <dd>{item.comment}</dd>
            </>
          )}
          {item.runId && (
            <>
              <dt>运行编号</dt>
              <dd>
                {item.runId}{' '}
                {item.canReadRun && (
                  <button className="text-button" type="button" onClick={() => setHistory(true)}>
                    查看运行
                  </button>
                )}
              </dd>
            </>
          )}
        </dl>
        {history && item.runId && (
          <TeamRunDialog id={item.runId} onClose={() => setHistory(false)} />
        )}
        {item.result && <DeploymentOutcome result={item.result} />}
        {review && (
          <Field label="审批意见" hint="驳回时必填。请勿输入密码、令牌或脚本。">
            <textarea
              value={comment}
              rows={3}
              maxLength={500}
              disabled={busy}
              onChange={(e) => setComment(e.target.value)}
            />
          </Field>
        )}
        {execute && (
          <label className="checkbox-row">
            <input
              type="checkbox"
              checked={confirmed}
              disabled={busy}
              onChange={(e) => setConfirmed(e.target.checked)}
            />
            我已核对入口、目标和变更说明，确认现在执行该版本
          </label>
        )}
        {['EXPIRED', 'STALE'].includes(item.status) && (
          <p>此申请已不可用，请重新预览并提交申请。</p>
        )}
        <ErrorBanner error={error} />
      </div>
      <div className="modal-footer">
        <button className="button secondary" disabled={busy} onClick={onClose}>
          返回
        </button>
        {own && item.canWithdraw && (
          <button className="button secondary" disabled={busy} onClick={() => void act('withdraw')}>
            撤回申请
          </button>
        )}
        {review && (
          <>
            <button
              className="button danger"
              disabled={busy || !comment.trim()}
              onClick={() => void act('REJECT')}
            >
              驳回
            </button>
            <button className="button primary" disabled={busy} onClick={() => void act('APPROVE')}>
              通过审批
            </button>
          </>
        )}
        {execute && (
          <button
            className="button primary"
            disabled={busy || !confirmed}
            onClick={() => void act('execute')}
          >
            确认执行
          </button>
        )}
      </div>
    </Modal>
  );
}

type UnknownDeployment = {
  runId: string;
  key: string;
  revision: number;
  projectName: string;
  serverName: string;
  flowName: string;
};
export function UnknownDeployments() {
  const pending = useResource<{ items: UnknownDeployment[] }>('/access/deployments/unknown', 30000);
  const [item, open] = useState<UnknownDeployment>();
  const [note, setNote] = useState('');
  const [error, setError] = useState('');
  const [busy, setBusy] = useState(false);
  async function reconcile() {
    if (!item || busy || !note.trim()) return;
    setBusy(true);
    try {
      await post('/access/deployments/' + encodeURIComponent(item.runId) + '/reconcile', {
        key: item.key,
        revision: item.revision,
        note,
      });
      open(undefined);
      void pending.reload();
    } catch (err) {
      setError(message(err));
    } finally {
      setBusy(false);
    }
  }
  if (pending.error) return <ErrorBanner error={pending.error} retry={pending.reload} />;
  if (!pending.data?.items.length) return null;
  return (
    <Section title="部署结果待核对" subtitle="请先确认旧任务已停止，并检查目标实际版本和业务状态。">
      {pending.data.items.map((row) => (
        <p key={row.runId}>
          {row.projectName} / {row.serverName} · {row.flowName} · {row.runId}{' '}
          <button
            className="text-button"
            onClick={() => {
              open(row);
              setNote('');
              setError('');
            }}
          >
            核对目标
          </button>
        </p>
      ))}
      {item && (
        <Modal
          title="解除部署阻塞"
          description={item.serverName + ' · 变更序号 ' + item.revision}
          onClose={() => open(undefined)}
          busy={busy}
        >
          <div className="form-body">
            <p>核对后允许新申请。此操作不会将失败运行标记为成功。</p>
            <Field label="核对结果及实际版本">
              <textarea
                maxLength={500}
                value={note}
                disabled={busy}
                onChange={(e) => setNote(e.target.value)}
              />
            </Field>
            {error && <p role="alert">{error}</p>}
            <button className="button primary" disabled={!note.trim() || busy} onClick={reconcile}>
              已确认旧写入结束，解除阻塞
            </button>
          </div>
        </Modal>
      )}
    </Section>
  );
}
