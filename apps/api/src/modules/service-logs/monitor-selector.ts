import { BadRequestException } from '@nestjs/common';
import type { ServiceLogType } from './service-log-config';

export type MonitorSelector =
  | { kind: 'RUNTIME_NAME' }
  | { kind: 'CONTAINER_NAME'; name: string }
  | { kind: 'COMPOSE_SERVICE'; project: string; service: string }
  | { kind: 'SYSTEMD_UNIT'; unit: string };

export function parseMonitorSelector(
  raw: unknown,
  type: ServiceLogType,
  runtimeName: string | null,
): MonitorSelector {
  const obj = raw as Record<string, unknown> | null;
  const name = (v: unknown): v is string =>
    typeof v === 'string' && /^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,162}$/.test(v);
  if (
    obj?.kind === 'RUNTIME_NAME' &&
    runtimeName &&
    /^[a-z0-9][a-z0-9.-]{0,246}$/.test(runtimeName)
  )
    return { kind: 'RUNTIME_NAME' };
  if (type === 'DOCKER' && obj?.kind === 'CONTAINER_NAME' && name(obj.name))
    return { kind: 'CONTAINER_NAME', name: obj.name };
  if (
    type === 'DOCKER' &&
    obj?.kind === 'COMPOSE_SERVICE' &&
    name(obj.project) &&
    name(obj.service)
  )
    return { kind: 'COMPOSE_SERVICE', project: obj.project, service: obj.service };
  if (
    type === 'SYSTEMD' &&
    obj?.kind === 'SYSTEMD_UNIT' &&
    typeof obj.unit === 'string' &&
    obj.unit.length <= 255 &&
    /^(?:[a-zA-Z0-9_.:@-]|\\x[0-9a-fA-F]{2})+\.service$/.test(obj.unit)
  )
    return { kind: 'SYSTEMD_UNIT', unit: obj.unit };
  throw new BadRequestException('请填写与部署类型对应的完整单元名、容器名或 Compose 项目和服务名');
}

export function systemdUnit(selector: MonitorSelector, runtimeName: string | null) {
  const valid = parseMonitorSelector(selector, 'SYSTEMD', runtimeName);
  return valid.kind === 'SYSTEMD_UNIT' ? valid.unit : runtimeName + '.service';
}
