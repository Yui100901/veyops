import type { ServiceLogCollection } from '../../models';
import type { MonitorStatus } from './monitor-activity';

export type RuntimeType = 'DOCKER' | 'SYSTEMD';
export type MonitorSelector =
  | { kind: 'RUNTIME_NAME' }
  | { kind: 'CONTAINER_NAME'; name: string }
  | { kind: 'COMPOSE_SERVICE'; project: string; service: string }
  | { kind: 'SYSTEMD_UNIT'; unit: string };

export interface LocationInput {
  serverId: string;
  type: RuntimeType;
  selector: MonitorSelector;
  logsEnabled: boolean;
  monitorEnabled: boolean;
  alertsEnabled: boolean;
}

export interface Observation {
  status: MonitorStatus;
  checkedAt: number | null;
  message: string;
  instances: {
    id: string;
    name: string;
    state: MonitorStatus;
    restarts: number | null;
    startedAt: string | null;
  }[];
}
export interface MonitorLocation extends LocationInput {
  id: string;
  serverName: string;
  observation?: Observation | null;
}
export interface ServiceMonitorRecord {
  id: string;
  name: string;
  projectId: string | null;
  serviceId: string | null;
  projectName: string | null;
  serviceName: string | null;
  runtimeName: string | null;
  revision: number;
  locations: MonitorLocation[];
}
export const runtimeLabels = { DOCKER: 'Docker', SYSTEMD: 'systemd' };
export const selectorLabels = {
  RUNTIME_NAME: '服务运行名',
  CONTAINER_NAME: '容器名',
  COMPOSE_SERVICE: 'Compose 服务',
  SYSTEMD_UNIT: 'systemd 单元',
};
export function selectorValue(
  type: RuntimeType,
  selector: MonitorSelector,
  runtimeName?: string | null,
) {
  switch (selector.kind) {
    case 'CONTAINER_NAME':
      return selector.name;
    case 'COMPOSE_SERVICE':
      return [selector.project, selector.service].filter(Boolean).join(' / ');
    case 'SYSTEMD_UNIT':
      return selector.unit;
    case 'RUNTIME_NAME':
      return runtimeName ? runtimeName + (type === 'SYSTEMD' ? '.service' : '') : '服务运行名';
  }
}
export function collectionLocations(value?: ServiceLogCollection): LocationInput[] {
  if (value?.locations) return value.locations;
  return (
    value?.serverIds.map((serverId) => ({
      serverId,
      type: value.mode,
      selector: { kind: 'RUNTIME_NAME' },
      logsEnabled: value.enabled,
      monitorEnabled: value.enabled,
      alertsEnabled: value.enabled,
    })) ?? []
  );
}
export function locationInput(location: LocationInput): LocationInput {
  const { serverId, type, selector, logsEnabled, monitorEnabled, alertsEnabled } = location;
  return { serverId, type, selector, logsEnabled, monitorEnabled, alertsEnabled };
}
// UI-only metadata. Manual edits drop the source, and additional positions never rename the service.
export interface ServiceNameDraft {
  name: string;
  suggestedBy?: number;
}

function containerName(value: string) {
  return value.replace(/^\//, '');
}

export function instanceDisplayName(type: RuntimeType, value: string) {
  return (type === 'DOCKER' ? containerName(value) : value.replace(/\.service$/, '')).slice(0, 100);
}

export function instanceLocation(serverId: string, type: RuntimeType, name: string): LocationInput {
  return {
    serverId,
    type,
    selector:
      type === 'DOCKER'
        ? { kind: 'CONTAINER_NAME', name: containerName(name) }
        : { kind: 'SYSTEMD_UNIT', unit: name },
    monitorEnabled: true,
    logsEnabled: false,
    alertsEnabled: false,
  };
}
export function locationError(locations: LocationInput[]) {
  const keys = new Set<string>();
  for (const [i, loc] of locations.entries()) {
    const prefix = '部署位置 ' + (i + 1) + ' ';
    if (!loc.serverId) return prefix + '需要选择服务器。';
    const s = loc.selector;
    if (s.kind === 'CONTAINER_NAME' && !s.name.trim()) return prefix + '需要填写容器名。';
    if (s.kind === 'COMPOSE_SERVICE' && (!s.project.trim() || !s.service.trim()))
      return prefix + '需要填写 Compose 项目和服务名。';
    if (s.kind === 'SYSTEMD_UNIT' && !s.unit.trim()) return prefix + '需要填写 systemd 单元名。';
    const key = JSON.stringify([loc.serverId, loc.type, s]);
    if (keys.has(key)) return prefix + '与已有位置重复。';
    keys.add(key);
  }
}
