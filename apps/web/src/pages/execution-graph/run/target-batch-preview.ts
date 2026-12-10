import { ApiError, apiResponse, readPlanIssue, type ExecutionPlanIssue } from '../../../api';
import type { Preview } from './ExecutionGraphPreview';

export interface TargetBatchPreview {
  configurationHash: string;
  targets: { serverId: string; preview: Preview }[];
}
export interface TargetCheckFailure {
  serverId: string;
  message: string;
  planIssue?: ExecutionPlanIssue;
}
type Progress = { completed: number; total: number; failure?: TargetCheckFailure };
type Event =
  | ({ type: 'progress' } & Progress)
  | { type: 'result'; data: TargetBatchPreview }
  | {
      type: 'error';
      status: number;
      message: string;
      failures?: TargetCheckFailure[];
      targets?: TargetBatchPreview['targets'];
      planIssue?: unknown;
    };

export function targetFailures(error?: ApiError): TargetCheckFailure[] {
  const list = error?.details?.targetFailures;
  if (!Array.isArray(list)) return [];
  return list.filter(
    (entry): entry is TargetCheckFailure =>
      typeof entry?.serverId === 'string' && typeof entry?.message === 'string',
  );
}

export async function previewTargets(
  base: string,
  body: unknown,
  signal: AbortSignal,
  onProgress: (value: Progress) => void,
): Promise<TargetBatchPreview> {
  const response = await apiResponse(base + '/preview-targets/stream', {
    method: 'POST',
    body: JSON.stringify(body),
    signal,
  });
  const reader = response.body?.getReader();
  if (!reader) throw new Error('未收到服务器核验结果，请重新预览。');
  const decoder = new TextDecoder();
  const fragments: string[] = [];
  try {
    for (;;) {
      const { done, value } = await reader.read();
      const lines = decoder.decode(value, { stream: !done }).split('\n');
      const partial = done ? '' : lines.pop()!;
      for (const part of lines) {
        fragments.push(part);
        const line = fragments.join('');
        fragments.length = 0;
        if (!line.trim()) continue;
        const event: Event = JSON.parse(line);
        if (event.type === 'progress') onProgress(event);
        else if (event.type === 'result' && event.data?.targets?.length) return event.data;
        else if (event.type === 'error')
          throw new ApiError(event.message, event.status, [], readPlanIssue(event.planIssue), {
            targetFailures: event.failures,
            targets: event.targets,
          });
        else throw new Error('服务器返回了无效的核验结果，请重新预览。');
      }
      if (partial) fragments.push(partial);
      if (done) throw new Error('核验连接已中断，请重新预览。');
    }
  } finally {
    await reader.cancel().catch(() => undefined);
    reader.releaseLock();
  }
}
