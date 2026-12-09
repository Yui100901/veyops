import { HttpException } from '@nestjs/common';
import { ExecutionPlanIssueError, type ExecutionPlanIssue } from './execution-plan-issue';

export interface TargetFailure {
  serverId: string;
  message: string;
  planIssue?: ExecutionPlanIssue;
}

export function targetFailure(serverId: string, cause: unknown): TargetFailure {
  return {
    serverId,
    message:
      cause instanceof HttpException && cause.getStatus() < 500
        ? cause.message
        : '服务器核验失败，请检查服务日志',
    ...(cause instanceof ExecutionPlanIssueError &&
      cause.getStatus() < 500 && { planIssue: cause.issue }),
  };
}

export class TargetBatchError extends HttpException {
  constructor(
    readonly failures: TargetFailure[],
    status: number,
  ) {
    super(failures[0]!.message, status);
  }
}
