export const monitorStatusNames = {
  PENDING: '等待采样',
  RUNNING: '运行中',
  STOPPED: '已停止',
  FAILED: '故障',
  RESTARTING: '重启中',
  MISSING: '实例未找到',
  UNREACHABLE: '无法连接',
  UNKNOWN: '状态未知',
} as const;

export type MonitorStatus = keyof typeof monitorStatusNames;

export const monitorEventNames = {
  RUNNING: '开始运行',
  STOPPED: '服务停止',
  FAILED: '服务故障',
  RESTARTING: '正在重启',
  RESTARTED: '发生重启',
  MISSING: '实例未找到',
  UNREACHABLE: '采集连接中断',
  UNKNOWN: '状态未知',
  RECOVERED: '恢复运行',
} as const;

export function monitorStatusTone(status: MonitorStatus) {
  if (status === 'RUNNING') return 'green';
  if (status === 'PENDING') return 'gray';
  return ['FAILED', 'STOPPED', 'MISSING'].includes(status) ? 'red' : 'amber';
}

export interface MonitorIssue {
  latestEventId?: string | null;
  monitorId: string;
  monitorName: string;
  projectId: string | null;
  projectName: string | null;
  locationId: string;
  serverName: string;
  type: 'DOCKER' | 'SYSTEMD';
  status: MonitorStatus;
  message: string;
}

export interface MonitorEvent extends MonitorIssue {
  instances?: { id: string; name: string }[];
  responses?: {
    planName: string;
    runId: string | null;
    projectId: string | null;
    taskId: string | null;
  }[];
  id: string;
  serverId: string;
  serviceId: string | null;
  kind: keyof typeof monitorEventNames;
  level: 'NORMAL' | 'WARNING' | 'FAILURE';
  createdAt: number;
}

export interface MonitorActivity {
  items: MonitorEvent[];
  issues: MonitorIssue[];
  issueCount: number;
  monitoredLocations: number;
}
