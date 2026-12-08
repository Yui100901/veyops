import { formatTime } from '../../api';

export type DeliveryTarget = {
  current: string | null;
  health: string | null;
  healthObservedAt: number | null;
  lastAttempt: string;
  at: number | null;
};

const failed = new Set(['FAILED', 'PARTIAL_FAILED', 'TIMED_OUT']);

export function DeliveryStatus({ targets }: { targets: DeliveryTarget[] }) {
  if (!targets.length) return null;
  const current = targets.filter(({ current }) => current != null);
  const uncertain = targets.filter(
    ({ current, health }) => current === 'NEEDS_ATTENTION' || health === 'UNKNOWN',
  );
  const unhealthy = current.filter(({ health }) => health === 'FAILED' || health === 'UNHEALTHY');
  const healthy = current.filter(({ health }) => health === 'HEALTHY');
  const unchecked = current.filter(
    ({ health }) => !health || ['PENDING', 'NOT_CHECKED'].includes(health),
  );
  const latestFailure = targets.filter(({ lastAttempt }) => failed.has(lastAttempt));
  const latestUncertain = targets.filter(({ lastAttempt }) => lastAttempt === 'NEEDS_ATTENTION');
  const running = targets.filter(({ lastAttempt }) => lastAttempt === 'RUNNING');
  const cancelled = targets.filter(({ lastAttempt }) => lastAttempt === 'CANCELLED');
  const checkedAt = Math.max(0, ...healthy.map(({ healthObservedAt }) => healthObservedAt ?? 0));
  const failedAt = Math.max(0, ...latestFailure.map(({ at }) => at ?? 0));
  return (
    <ul className="project-delivery-status">
      <li>{current.length ? `${current.length} 处已激活` : '暂无已激活版本'}</li>
      {healthy.length > 0 && (
        <li>
          {healthy.length} 处已健康{checkedAt > 0 && <> · {formatTime(checkedAt)}</>}
        </li>
      )}
      {unchecked.length > 0 && <li>{unchecked.length} 处未检测</li>}
      {unhealthy.length > 0 && <li>{unhealthy.length} 处健康检查失败</li>}
      {uncertain.length > 0 && <li>{uncertain.length} 处待核查</li>}
      {running.length > 0 && <li>{running.length} 次发布执行中</li>}
      {cancelled.length > 0 && <li>{cancelled.length} 次最近发布已取消</li>}
      {latestFailure.length > 0 && (
        <li>
          {latestFailure.length} 次最近发布失败{failedAt > 0 && <> · {formatTime(failedAt)}</>}
        </li>
      )}
      {latestUncertain.length > 0 && <li>{latestUncertain.length} 次最近发布待核查</li>}
    </ul>
  );
}
