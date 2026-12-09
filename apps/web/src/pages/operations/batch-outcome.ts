import type { TaskTarget } from '../../models';

type Result = 'PENDING' | 'RUNNING' | 'SUCCESS' | 'FAILED' | 'NOT_STARTED' | 'UNKNOWN';

export function batchOutcome(
  target: Pick<TaskTarget, 'status' | 'startedAt' | 'sshFailure' | 'exitCode'>,
): { result: Result; label: string } {
  switch (target.status) {
    case 'PENDING':
      return { result: 'PENDING', label: '待开始' };
    case 'RUNNING':
      return { result: 'RUNNING', label: '执行中' };
    case 'SUCCESS':
      return { result: 'SUCCESS', label: '成功' };
    case 'NEEDS_ATTENTION':
      if (target.startedAt === null) return { result: 'NOT_STARTED', label: '任务中断前未开始' };
      break;
    case 'CANCELLED':
      return target.startedAt === null
        ? { result: 'NOT_STARTED', label: '未开始即取消' }
        : { result: 'UNKNOWN', label: '取消后待核查' };
    case 'TIMED_OUT':
      return target.sshFailure === 'CONNECTION'
        ? { result: 'FAILED', label: 'SSH 连接超时' }
        : { result: 'UNKNOWN', label: '执行超时，结果待核查' };
    case 'FAILED':
      if (target.sshFailure === 'CONNECTION') return { result: 'FAILED', label: 'SSH 连接失败' };
      if (target.sshFailure === 'AUTHENTICATION') return { result: 'FAILED', label: 'SSH 认证失败' };
      if (target.exitCode != null && target.exitCode !== 0)
        return { result: 'FAILED', label: '退出码 ' + target.exitCode };
  }
  return { result: 'UNKNOWN', label: '结果未知' };
}
