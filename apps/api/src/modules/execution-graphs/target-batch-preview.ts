import { HttpException } from '@nestjs/common';
import { targetFailure, TargetBatchError, type TargetFailure } from '../../core/target-batch-error';

export const targetPreviewConcurrency = 4;

export interface TargetPreviewProgress {
  completed: number;
  total: number;
  serverId?: string;
  failure?: TargetFailure;
}

export async function prepareTargets<T>(
  ids: string[],
  prepare: (serverId: string) => Promise<T>,
  onProgress?: (progress: TargetPreviewProgress) => void,
  signal?: AbortSignal,
) {
  const prepared = new Array<{ serverId: string; plan: T }>(ids.length);
  const failures = new Array<{ failure: TargetFailure; status: number } | undefined>(ids.length);
  let next = 0;
  let completed = 0;
  onProgress?.({ completed, total: ids.length });
  async function checkTargets() {
    while (next < ids.length && !signal?.aborted) {
      const index = next++;
      const serverId = ids[index]!;
      try {
        prepared[index] = { serverId, plan: await prepare(serverId) };
      } catch (error) {
        failures[index] = {
          failure: targetFailure(serverId, error),
          status: error instanceof HttpException ? error.getStatus() : 500,
        };
      }
      onProgress?.({
        completed: ++completed,
        total: ids.length,
        serverId,
        failure: failures[index]?.failure,
      });
    }
  }
  await Promise.all(
    Array.from({ length: Math.min(ids.length, targetPreviewConcurrency) }, checkTargets),
  );
  signal?.throwIfAborted();
  const rejected = failures.flatMap((result) => (result ? [result] : []));
  if (rejected.length) {
    throw new TargetBatchError(
      rejected.map(({ failure }) => failure),
      rejected[0]!.status,
    );
  }
  return prepared;
}
