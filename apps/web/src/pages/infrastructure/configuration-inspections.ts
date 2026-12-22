export const inspectionsPath = '/configuration-inspections';

export const fieldNames: Record<string, string> = {
  distribution: 'Linux 发行版',
  kernel: '内核版本',
  architecture: '处理器架构',
  processors: '在线逻辑 CPU 数',
  memory: '物理内存总量（KiB）',
  swap: '交换空间总量（KiB）',
  cgroup: 'cgroup 文件系统',
  docker: 'Docker Engine 版本',
  compose: 'Docker Compose 版本',
};
export const inspectionStatuses = { DRIFT: '偏离', UNKNOWN: '未知', MATCH: '符合' };
export type InspectionStatus = keyof typeof inspectionStatuses;
export type ConfigurationBaseline = {
  groupId: string;
  groupName: string;
  version: number;
  fields: string[];
  values: Record<string, string>;
  referenceServerId: string;
  referenceServerName: string;
  confirmedAt: number;
  intervalMinutes: number | null;
  pausedReason?: string;
  pausedIntervalMinutes?: number;
};
export type InspectionSummary = {
  id: string;
  groupId: string | null;
  groupName: string | null;
  createdAt: number;
  source: 'MANUAL' | 'SCHEDULED';
  baselineVersion: number | null;
  referenceServerId: string | null;
  referenceServerName: string | null;
  counts: Record<InspectionStatus, number>;
};
export type InspectionHost = {
  serverId: string;
  name: string;
  sampledAt: number;
  reason?: string;
  sampleStatus: 'OK' | 'PARTIAL' | 'UNAVAILABLE';
  lastSuccessfulAt: number | null;
  status: InspectionStatus;
  fields: {
    key: string;
    expected: string | null;
    actual: string | null;
    previous: string | null;
    status: 'EQUAL' | 'DIFFERENT' | 'UNKNOWN';
    changed: boolean;
    firstDifferentAt: number | null;
  }[];
};
export type InspectionReport = InspectionSummary & {
  groupVersionAtSampling: number;
  fields: string[];
  values: Record<string, string>;
  hosts: InspectionHost[];
};

export function comparisonPath(view: string) {
  return '/servers?comparison=' + encodeURIComponent(view);
}

export function inspectionReference(report: InspectionSummary) {
  if (report.baselineVersion !== null) return '基线 v' + report.baselineVersion;
  return report.referenceServerName ? '参考机 · ' + report.referenceServerName : '未设参考机';
}

const inspectionDate = new Intl.DateTimeFormat('zh-CN', {
  dateStyle: 'short',
  timeStyle: 'medium',
  hour12: false,
});
export function inspectionTime(time: number | null) {
  return time === null ? '—' : inspectionDate.format(time);
}
