import { BadRequestException } from '@nestjs/common';
import { shellQuote as q } from '../pipelines/pipeline.validation';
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

export function dockerInstanceSelection(selector: MonitorSelector, runtimeName: string | null) {
  const valid = parseMonitorSelector(selector, 'DOCKER', runtimeName);
  const compose = valid.kind === 'COMPOSE_SERVICE';
  const format = compose
    ? '{{.ID}}\t{{.Names}}\t{{json (.Label "com.docker.compose.project")}}\t{{json (.Label "com.docker.compose.service")}}'
    : '{{.ID}}\t{{.Names}}\t{{json (.Label "io.veyops.service")}}';
  const command = (filters: string[]) =>
    'docker ps -a --no-trunc --format ' +
    q(format) +
    filters.map((f) => ' --filter ' + q(f)).join('');
  const name = valid.kind === 'CONTAINER_NAME' ? valid.name : runtimeName;
  const nameFilter = 'name=^/' + name?.replace(/\./g, '\\.') + '$';
  const script = compose
    ? command([
        'label=com.docker.compose.project=' + valid.project,
        'label=com.docker.compose.service=' + valid.service,
      ])
    : valid.kind === 'RUNTIME_NAME'
      ? command(['label=io.veyops.service=' + name]) + '\n' + command([nameFilter])
      : command([nameFilter]);
  return {
    script,
    parse(output: string) {
      const found = new Map<string, { id: string; name: string }>();
      for (const line of output.split(/\r?\n/).filter(Boolean)) {
        const fields = line.split('\t');
        const [id, instance] = fields;
        if (
          fields.length !== (compose ? 4 : 3) ||
          !/^[a-f0-9]{64}$/.test(id ?? '') ||
          !instance ||
          !/^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,254}$/.test(instance)
        )
          throw new Error('Docker 容器清单格式无效');
        const [label, service] = fields.slice(2).map((field) => {
          const value: unknown = JSON.parse(field);
          if (typeof value !== 'string') throw new Error('Docker 容器标签格式无效');
          return value;
        });
        if (
          compose
            ? label === valid.project && service === valid.service
            : valid.kind === 'CONTAINER_NAME'
              ? instance === name
              : label === name || (!label && instance === name)
        )
          found.set(id!, { id: id!, name: instance });
      }
      if (found.size > 16) throw new Error('单个部署位置最多匹配 16 个容器');
      return [...found.values()].sort((a, b) => a.name.localeCompare(b.name));
    },
  };
}
