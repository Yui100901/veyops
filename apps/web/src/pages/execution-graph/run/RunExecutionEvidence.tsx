import { ReportEvidence, type ReportRow } from './ReportEvidence';
import { formatTime } from '../../../api';
import { Status } from '../../../components';

const cacheStates = {
  HIT: '已命中',
  MISS: '未命中',
  REBUILD: '指定重建',
  SKIP: '本次跳过',
  UNAVAILABLE: '缓存不可用，按原命令安装',
  UNPINNED: '无可校验的依赖包',
  CORRUPT: '缓存损坏，按原命令安装',
  BYPASS_SECRETS: '注入机密，本次跳过',
};
export type ExecutionEvidence = {
  dependencyCaches?: {
    nodeId: string;
    durationMs: number;
    cache: {
      tool: string;
      status: keyof typeof cacheStates;
      restoredBytes: number;
      savedBytes: number;
      maxMiB: number;
    };
  }[];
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
      {item.dependencyCaches?.map(({ nodeId, cache, durationMs }) => (
        <div className="graph-field-card" key={nodeId}>
          <strong>
            {title(nodeId)} · {cache.tool} 依赖缓存 · {cacheStates[cache.status]}
          </strong>
          <p>
            恢复 {cache.restoredBytes.toLocaleString()} 字节 · 保存{' '}
            {cache.savedBytes.toLocaleString()} 字节 · 安装用时 {(durationMs / 1000).toFixed(2)} 秒
          </p>
        </div>
      ))}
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
