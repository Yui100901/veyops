import type { ModuleSelection } from '../../modules';
import { projectGraphPath, projectEntryPath } from '../projects/project-workspace-route';

export interface Definition {
  id: string;
  label: string;
  requires: string[] | null;
  optional: string[] | null;
  provides: string[];
}

export type Intent = 'ENABLE' | 'DISABLE';
export type Entry = {
  kind: string;
  id: string;
  name: string;
  projectId?: string;
  status?: string;
  protocol?: string;
  version?: number;
  waiting?: number;
};
export interface Impact {
  revision: number;
  module: string;
  action: Intent;
  affected: string[];
  enabled: string[];
  items: Entry[];
  counts: Record<string, number>;
  waiting: number;
  token: string;
}
export type Audit = {
  revision: number;
  phase: 'ENABLING' | 'DRAINING' | 'DISABLED' | 'ENABLED' | 'FAILED' | 'INITIAL';
  action: Intent;
  actorId: string;
  module: string;
  reason: string;
  problem?: string;
  createdAt: number;
  updatedAt: number;
  affected: string[];
};
export interface Management {
  definitions: Definition[];
  capabilities: ModuleSelection;
  current: Omit<Audit, 'affected'> & { deadline?: number; impact?: Impact };
  progress: { waiting: number; tasks: number; runs: number; needsAttention: number };
  history: Audit[];
}

export const names: Record<string, string> = {
  READY: '已启用',
  DEGRADED: '连接异常',
  DISABLED: '已停用',
  UNCONFIGURED: '待配置',
  NOT_INSTALLED: '未安装',
  DRAINING: '排空中',
  ENABLING: '启用中',
  ENABLED: '已启用',
  FAILED: '启用失败',
  PAUSED: '已暂停',
  ACTIVE: '正常',
  RUNNING: '执行中',
  PENDING: '待执行',
  WAITING: '等待中',
  WAITING_APPROVAL: '待审批',
  ACCEPTED: '已受理',
  DISPATCHING: '已下发',
  ARCHIVED: '已归档',
  INACTIVE: '未激活',
  SUCCESS: '成功',
  CANCELLED: '已取消',
  QUEUED: '排队中',
  CANCEL_REQUESTED: '正在取消',
  NEEDS_ATTENTION: '待核实',
};
export const descriptions: Record<string, string> = {
  core: '运行基础服务，管理系统设置、审计、队列和备份。',
  access: '管理登录会话、账号与资源访问权限。',
  credentials: '保管服务器、网关和第三方接入所需的凭据。',
  resources: '查找资源，查看跨模块的引用关系。',
  nodes: '管理节点、节点组、类型和能力定义。',
  servers: '通过 SSH 连接服务器并校验主机身份。',
  https: '接入 HTTPS 网关、设备上报与控制回执。',
  mqtt: '连接外部 Broker，订阅设备消息并下发指令。',
  wss: '接收设备的安全 WebSocket 连接，跟踪进度和回执。',
  telemetry: '记录节点属性与采样历史。',
  events: '分发资源事件，管理订阅、阈值与去重。',
  actions: '预览、确认和分批执行节点动作，核实各目标结果。',
  operations: '执行服务器命令、运维方案、文件操作和计划任务。',
  projects: '组织项目、资源授权和场景实例。',
  flows: '编排、触发和跟踪执行链，处理人工确认。',
  containers: '管理容器、镜像和批量操作。',
  delivery: '管理 Git 来源、构建产物、部署、审批与回滚。',
  monitor: '独立采样服务和主机，管理维护窗口与告警。',
  logs: '采集和查询日志，提取日志事件。',
  notifications: '发送站内通知和邮件。',
  ai: '按授权提供模型对话、操作建议与诊断工具。',
};

export const kinds: Record<string, string> = {
  CONNECTION: '协议连接',
  GATEWAY: '网关',
  NODE: '节点',
  GROUP: '节点组',
  PROJECT: '项目',
  ROLE: '项目角色',
  GRANT: '资源授权',
  OPERATION: '项目操作',
  FLOW: '执行链',
  DRAFT: '画布草稿',
  TASK: '任务',
  RUN: '运行',
  SCHEDULE: '运维计划',
  PROPERTY_RULE: '属性规则',
  SUBSCRIPTION: '事件订阅',
  TRIGGER: '触发器',
  PROTECTION: '数据保护',
  MONITOR: '监控',
  SERVICE: '服务',
  MODEL: '模型服务',
};
export const changing = (phase: string) => phase === 'DRAINING' || phase === 'ENABLING';
export function label(list: Definition[], id: string) {
  return list.find((d) => d.id === id)?.label ?? id;
}
export function stateOf(data: Management, id: string) {
  const { current, capabilities } = data;
  if (current.impact?.affected.includes(id) && changing(current.phase)) return current.phase;
  if (current.phase === 'FAILED' && current.module === id && !capabilities.enabled.includes(id))
    return 'FAILED';
  return capabilities.availability[id]?.state ?? 'NOT_INSTALLED';
}

export function detailLink(entry: Entry, plan: ModuleSelection) {
  const id = encodeURIComponent(entry.id);
  const has = (name: string) => plan.enabled.includes(name);
  const p = entry.projectId;
  switch (entry.kind) {
    case 'NODE':
      return has('nodes') && '/nodes?nodeId=' + id;
    case 'GROUP':
      return has('nodes') && '/nodes?groupId=' + id;
    case 'GATEWAY':
      return has('https') && '/nodes?tab=gateways&gatewayId=' + id;
    case 'CONNECTION':
      return (
        entry.protocol &&
        has(entry.protocol.toLowerCase()) &&
        '/nodes?tab=connectors&protocol=' + entry.protocol.toLowerCase() + '&endpointId=' + id
      );
    case 'PROJECT':
      return has('projects') && projectEntryPath(entry.id, 'overview', {});
    case 'FLOW':
      return has('flows') && p && projectGraphPath(p, { start: entry.id });
    case 'DRAFT':
      return has('flows') && p && projectGraphPath(p);
    case 'RUN':
      return has('flows') && p && projectGraphPath(p, { run: entry.id });
    case 'ROLE':
      return has('projects') && p && projectEntryPath(p, 'scenes', {});
    case 'GRANT':
    case 'PROPERTY_RULE':
      return has('projects') && p && projectEntryPath(p, 'permissions', {});
    case 'OPERATION':
      return has('flows') && p && projectEntryPath(p, 'operations', {});
    case 'TRIGGER':
    case 'SUBSCRIPTION':
      return has('flows') && p && projectEntryPath(p, 'triggers', {});
    case 'TASK':
      return '/tasks/' + id;
    case 'MONITOR':
      return has('monitor') && '/service-management/' + id;
    case 'SCHEDULE':
      return has('operations') && '/operations/schedules?scheduleId=' + id;
    case 'SERVICE':
    case 'PROTECTION':
      return has('delivery') && p && projectEntryPath(p, 'services', { serviceId: entry.id });
    case 'MODEL':
      return has('ai') && '/settings';
  }
}
