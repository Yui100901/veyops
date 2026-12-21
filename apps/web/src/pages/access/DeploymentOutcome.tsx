import { Status } from '../../components';

const verificationLabels = {
  UNCONFIGURED: '未配置业务验证',
  PENDING: '业务验证待执行',
  NOT_RUN: '业务验证未执行',
  PASSED: '业务验证通过',
  FAILED: '业务验证失败',
  TIMED_OUT: '业务验证超时',
  UNKNOWN: '业务验证结果未知',
};
export type DeploymentResult = {
  status: string;
  verification: keyof typeof verificationLabels;
  verificationNode?: string;
  applied: boolean;
  unknown: boolean;
  changing: boolean;
  current: boolean;
  latestVerified: boolean;
  currentUnknown: boolean;
  previousVerified?: string;
  restores?: string;
  revertedBy?: string;
  recoverable: boolean;
};
export type Recovery = { serverId: string; flowId: string };
export function DeploymentOutcome({
  result,
  compact = false,
}: {
  result: DeploymentResult;
  compact?: boolean;
}) {
  return (
    <div className={compact ? 'cell-sub' : 'access-review'}>
      <span>
        执行结果 <Status value={result.status} />
      </span>
      <div>
        {result.unknown ? '本次写入结果未知' : result.applied ? '已写入' : '尚未确认写入'} ·{' '}
        <strong>{verificationLabels[result.verification] ?? '业务验证结果未知'}</strong>
      </div>
      {result.current && <span className="tag">当前在用</span>}
      {result.latestVerified && <span className="tag">最近验证通过</span>}
      {result.changing ? (
        <span className="tag">目标变更中</span>
      ) : (
        result.currentUnknown && <span className="tag">当前版本未知</span>
      )}
      {result.restores && <span className="tag">已完成回滚</span>}
      {result.revertedBy && <span className="tag">已被回滚</span>}
      {!compact && (
        <>
          {result.verificationNode && <div>验证节点 · {result.verificationNode}</div>}
          {result.previousVerified && <div>部署前验证通过的运行 · {result.previousVerified}</div>}
          {result.restores && <div>已恢复运行 {result.restores} 的原件</div>}
          {result.revertedBy && <div>回滚运行 · {result.revertedBy}</div>}
          {result.current && result.verification !== 'PASSED' && (
            <p>当前写入尚未通过业务验证。请核对实际服务，平台不会自动回滚。</p>
          )}
        </>
      )}
    </div>
  );
}
