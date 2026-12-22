import type { Server } from '../../models';
import { useResource } from '../../api';

export type State = 'PUBLISHED' | 'DRAFT' | 'DISABLED';
export const stateLabels = { PUBLISHED: '已发布', DRAFT: '草稿', DISABLED: '停用' };
export type Named = { id: string; name: string };
export type Category = Named & { builtin: boolean; revision: number };
export type Value = boolean | number | string;
export type Values = Record<string, Value>;
export type FieldType = 'text' | 'number' | 'integer' | 'boolean' | 'enum' | 'credential';
export type Limit = { min?: number; max?: number; options?: string[] };
export type Descriptor = Limit & {
  property?: 'STATE' | 'METRIC' | 'SETTING';
  intervalSeconds?: number;
  setBy?: { key: string; version: number; parameter: string; withinSeconds: number };
  type: FieldType;
  key: string;
  label: string;
  unit?: string;
  required?: boolean;
  default?: Value;
};
export type VersionRef = { id: string; version: number };
export type Definition = Category & VersionRef & { state: State; fields: Descriptor[] };
export type Template = Definition & {
  categoryId: string;
  typeRevision: number;
  defaults: VersionRef[];
  summary: { id: string; key: string }[];
};
export type Capability = Definition & {
  direction: 'ACTION' | 'REPORT';
  adapter: 'GATEWAY' | 'SSH' | 'HTTPS' | 'INSTANCE';
  policy?: {
    reportMode?: 'SNAPSHOT' | 'DELTA';
    automation: boolean;
    approval?: string;
    timeoutSeconds?: number;
    receipt?: string;
    retry?: string;
  };
  permission: 'ADMIN' | 'OPERATOR' | 'DEVICE';
  batch: boolean;
  result: Descriptor[];
};
export type Binding = Capability & {
  bindingRevision: number;
  protocol?: string;
  source: 'TEMPLATE' | 'INSTANCE';
  limits: Record<string, Limit>;
  enabled: boolean;
  ready: boolean;
  canControl: boolean;
  reason?: string;
  intervalSeconds?: number;
};
export type Freshness = 'NEVER' | 'FRESH' | 'STALE';
export type Summary = VersionRef & {
  key: string;
  label: string;
  unit: string;
  value?: Value | null;
  freshness: Freshness;
  observedAt?: number;
};
export type NodeRow = Named & {
  description: string;
  tags: string[];
  typeId: string;
  typeName: string;
  typeVersion: number;
  state: 'ACTIVE' | 'PAUSED' | 'REMOVED';
  revision: number;
  categoryName: string;
  categoryId: string;
  groups: Named[];
  summary?: Summary[];
  lastContactAt?: number | null;
  host?: string;
  connectionStatus?: string;
};
export type NodeDetail = NodeRow & { server?: Server; bindings: Binding[]; properties: Values };
export type GroupMember = Named & { typeId: string; typeName: string; state: NodeRow['state'] };
export type GroupAction = Capability & { ready: boolean; blockedReasons: string[] };
export type NodeGroup = Named & {
  description: string;
  nodeIds: string[];
  members: GroupMember[];
  memberCount: number;
  revision: number;
  memberRevision: number;
  composition: 'MIXED' | 'EMPTY' | 'SINGLE_TYPE';
  types: (Named & { count: number })[];
  blockedReasons: string[];
  commonActions: GroupAction[];
  canControl: boolean;
};
export type Page = { items: NodeRow[]; total: number; page: number; pageSize: number };
export type Catalog = { types: Template[]; categories: Category[]; capabilities: Capability[] };

export function useCatalog() {
  const types = useResource<Template[]>('/node-types');
  const categories = useResource<Category[]>('/node-categories');
  const capabilities = useResource<Capability[]>('/node-capabilities');
  return {
    data: {
      types: types.data ?? [],
      categories: categories.data ?? [],
      capabilities: capabilities.data ?? [],
    },
    error: types.error || categories.error || capabilities.error,
    loading: types.loading || categories.loading || capabilities.loading,
    reload: () => Promise.all([types.reload(), categories.reload(), capabilities.reload()]),
  };
}
export const refKey = (v: VersionRef) => v.id + '@' + v.version;
export const byVersion = <T extends VersionRef>(rows: T[], ref: VersionRef) =>
  rows.find((v) => refKey(v) === refKey(ref));
export const findTemplate = (catalog: Catalog, node: NodeRow) =>
  byVersion(catalog.types, { id: node.typeId, version: node.typeVersion });
export const parseTags = (input: string) =>
  Array.from(
    new Set(
      input
        .split(/[,，\n]/)
        .map((x) => x.trim())
        .filter(Boolean),
    ),
  );
export const transportLabels = {
  INSTANCE: '按实例接入',
  GATEWAY: '受管网关',
  HTTPS: 'HTTPS 上报',
  SSH: 'SSH 命令',
};
export const roleLabels = {
  ADMIN: '仅管理员',
  OPERATOR: '管理员与全局操作员',
  DEVICE: '独立上报身份',
};
export function reasonLabel(reason?: string) {
  const labels: Record<string, string> = {
    NODE_INACTIVE: '节点已暂停',
    DISABLED: '能力已关闭或停用',
    NOT_CONFIGURED: '待配置接入身份',
    REVIEW_REQUIRED: '有设备操作待核实，请先前往任务中心',
    PROTECTED: '请经发布审批操作',
    EMPTY_GROUP: '空组不能整组控制',
    MIXED_TYPES: '混合组不能整组控制',
    NO_COMMON_ACTION: '没有共同的批量动作',
    INCOMPATIBLE_PARAMETERS: '成员参数约束无交集',
    TARGET_NOT_READY: '组内有成员未就绪',
    FORBIDDEN: '当前账号无控制权限',
    PROTECTED_TARGET: '存在受生产保护的服务器',
  };
  return reason ? (labels[reason] ?? reason) : '';
}
