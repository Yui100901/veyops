import { ReportEvidence, type ReportRow } from './ReportEvidence';
import { formatTime } from '../../../api';
import { Status } from '../../../components';

export type ExecutionEvidence = {
  reports?: ReportRow[];
  executionLimit?: {
    timeoutSeconds: number;
    expiresAt?: number;
    timedOut?: boolean;
    nodeIds?: string[];
  };
  stepAttempts?: {
    nodeId: string;
    attempt: number;
    status: string;
    exitCode?: number;
    startedAt?: number;
    finishedAt?: number;
  }[];
};

export function RunExecutionEvidence({
  item,
}: {
  item: ExecutionEvidence & { nodes?: { nodeId: string; name?: string }[] };
}) {
  const limit = item.executionLimit;
  const title = (id: string) => item.nodes?.find((n) => n.nodeId === id)?.name || id;
  return (
    <>
      {limit && (
        <p className="field-note">
          整链时限 · {limit.timeoutSeconds} 秒 ·{' '}
          {limit.expiresAt ? '截止 ' + formatTime(limit.expiresAt) : '获得执行槽位后开始计时'}
          {limit.timedOut && (
            <strong>
              {' '}
              · 整链超时{limit.nodeIds?.length ? ' · ' + limit.nodeIds.map(title).join('、') : ''}
            </strong>
          )}
        </p>
      )}
      {!!item.reports?.length && <ReportEvidence reports={item.reports} title={title} />}
      {!!item.stepAttempts?.length && (
        <details>
          <summary>步骤重试记录</summary>
          {item.stepAttempts.map((row) => (
            <p key={row.nodeId + '-' + row.attempt}>
              {title(row.nodeId)} · 第 {row.attempt} 次 · <Status value={row.status} />
              {row.exitCode != null && ' · 退出码 ' + row.exitCode}
              {row.startedAt &&
                row.finishedAt &&
                ' · 耗时 ' + ((row.finishedAt - row.startedAt) / 1000).toFixed(2) + ' 秒'}
            </p>
          ))}
        </details>
      )}
    </>
  );
}
