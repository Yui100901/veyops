import type { GraphFlow } from './execution-graph-definition';
import type { SimplifiedStart } from './simplified-flow';

export const entrySourceLabels = {
  MANUAL: '手动运行',
  API: 'API 规则',
  WEBHOOK: 'Webhook',
  CRON: '定时与轮询',
  UPSTREAM: '上游执行链',
  RESOURCE_EVENT: '资源事件',
  FLOW_CALL: '流程调用',
} as const;
export type EntrySource = keyof typeof entrySourceLabels;
export const sourceOptions = Object.keys(entrySourceLabels) as EntrySource[];

export function entrySources(start?: SimplifiedStart): EntrySource[] {
  return start?.allowedSources ?? sourceOptions.filter((k) => k !== 'RESOURCE_EVENT');
}

export function canStartManually(flow: Pick<GraphFlow, 'nodes'>) {
  return entrySources(flow.nodes.find((n) => n.type === 'START')?.start).includes('MANUAL');
}

export function sourceSummary(start?: SimplifiedStart) {
  return (
    entrySources(start)
      .map((k) => entrySourceLabels[k])
      .join('、') || '已暂停全部新启动'
  );
}
