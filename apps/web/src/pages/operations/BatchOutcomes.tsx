import { useState } from 'react';
import { activeTask, useTaskLogs } from '../../api';
import { ErrorBanner, Section, Status } from '../../components';
import type { Task, TaskTarget, User } from '../../models';
import type { DeliveryTaskStep } from '../delivery/DeliveryTaskStages';

function outcome(t: TaskTarget) {
  switch (t.status) {
    case 'PENDING':
      return '待开始';
    case 'RUNNING':
      return '执行中';
    case 'SUCCESS':
      return '成功';
    case 'CANCELLED':
      return t.startedAt ? '取消后待核查' : '未开始即取消';
    case 'TIMED_OUT':
      return '执行超时';
    case 'FAILED':
      if (t.sshFailure === 'CONNECTION') return 'SSH 连接失败';
      if (t.sshFailure === 'AUTHENTICATION') return 'SSH 认证失败';
      if (t.exitCode != null && t.exitCode !== 0) return '退出码 ' + t.exitCode;
  }
  return '结果未知';
}

function TargetEvidence({
  task,
  target,
  steps,
}: {
  task: Task;
  target: TaskTarget;
  steps: DeliveryTaskStep[];
}) {
  const logs = useTaskLogs(task.id, {
    targetId: target.id,
    interval: activeTask(task.status) ? 2000 : 0,
  });
  return (
    <div className="batch-evidence">
      {steps
        .filter((s) => s.serverId === target.serverId)
        .map((s) => (
          <div key={s.id}>
            {s.order + 1}. {s.name} <Status value={s.status} />{' '}
            {s.exitCode != null && '退出码 ' + s.exitCode}
          </div>
        ))}
      {target.errorSummary && <p>{target.errorSummary}</p>}
      <ErrorBanner error={logs.error} />
      <pre className="task-logs">{logs.data.content || '暂无单机日志，可查看下方任务总日志。'}</pre>
    </div>
  );
}

export function BatchOutcomes({
  task,
  targets,
  steps,
  user,
}: {
  task: Task;
  targets: TaskTarget[];
  steps: DeliveryTaskStep[];
  user: User;
}) {
  const [selected, setSelected] = useState<string[]>([]);
  const [detail, setDetail] = useState('');
  const [copyMessage, setCopyMessage] = useState('');
  const [manualCopy, setManualCopy] = useState('');
  const groups = new Map<string, TaskTarget[]>();
  let succeeded = 0,
    running = 0,
    pending = 0,
    cancelled = 0,
    unknown = 0;
  for (const target of targets) {
    const kind = outcome(target);
    if (kind === '成功') {
      succeeded++;
      continue;
    }
    if (kind === '待开始') {
      pending++;
      continue;
    }
    if (kind === '执行中') {
      running++;
      continue;
    }
    if (kind === '未开始即取消') cancelled++;
    if (kind === '结果未知' || kind === '取消后待核查') unknown++;
    const group = groups.get(kind) ?? [];
    group.push(target);
    groups.set(kind, group);
  }
  const canSelect =
    user.role === 'ADMIN' || (user.role === 'OPERATOR' && user.id === task.createdBy);
  const selection = new URLSearchParams({ sourceTask: task.id });
  for (const id of selected) selection.append('server', id);
  async function copy(rows: TaskTarget[]) {
    const list = rows.map((t) => t.serverName + '\t' + t.host).join('\n');
    try {
      await navigator.clipboard.writeText(list);
      setManualCopy('');
      setCopyMessage('已复制 ' + rows.length + ' 台服务器');
    } catch {
      setManualCopy(list);
      setCopyMessage('请选择并复制名单');
    }
  }
  return (
    <Section title="批量执行汇总" body="compact">
      <p className="batch-counts">
        {[
          '已选 ' + targets.length,
          '成功 ' + succeeded,
          '执行中 ' + running,
          '待开始 ' + pending,
          '已知失败 ' + (targets.length - succeeded - running - pending - cancelled - unknown),
          '未开始即取消 ' + cancelled,
          '待核查 ' + unknown,
        ].map((item) => (
          <span key={item}>{item}</span>
        ))}
      </p>
      {unknown > 0 && <p className="field-note">部分远端操作可能已生效，请先核查对应服务器。</p>}
      {Array.from(groups, ([kind, rows]) => (
        <div className="batch-outcome-group" key={kind}>
          <div className="workbench-actions">
            <strong>
              {kind} · {rows.length}
            </strong>
            <button
              type="button"
              className="button small secondary"
              onClick={() => void copy(rows)}
            >
              复制名单
            </button>
          </div>
          {rows.map((t) => (
            <div key={t.id}>
              <div className="workbench-actions">
                {canSelect && t.serverId && (
                  <input
                    type="checkbox"
                    aria-label={'选择 ' + t.serverName}
                    checked={selected.includes(t.serverId)}
                    onChange={(e) =>
                      setSelected(
                        e.target.checked
                          ? [...selected, t.serverId]
                          : selected.filter((id) => id !== t.serverId),
                      )
                    }
                  />
                )}
                <span>
                  {t.serverName} · {t.host}
                </span>
                <button
                  type="button"
                  className="button small secondary"
                  aria-expanded={detail === t.id}
                  onClick={() => setDetail(detail === t.id ? '' : t.id)}
                >
                  步骤与日志
                </button>
              </div>
              {detail === t.id && (
                <TargetEvidence key={t.id} task={task} target={t} steps={steps} />
              )}
            </div>
          ))}
        </div>
      ))}
      {copyMessage && <p role="status">{copyMessage}</p>}
      {manualCopy && (
        <textarea
          aria-label="服务器名单"
          readOnly
          value={manualCopy}
          onFocus={(e) => e.target.select()}
        />
      )}
      {canSelect && selected.length > 0 && (
        <a className="button" href={'#/operations/tasks?' + selection}>
          用这 {selected.length} 台服务器打开新命令
        </a>
      )}
    </Section>
  );
}
