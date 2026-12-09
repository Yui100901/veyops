import { BadGatewayException } from '@nestjs/common';
import { listContainers, labels, containerPath } from '../../infrastructure/docker/containers';
import type { DockerEngine } from '../../infrastructure/docker/engine';
import { matchesRuntimeSelector, type HostRuntime } from './host-runtime-inventory';
import { parseMonitorSelector, type MonitorSelector } from './monitor-selector';

export async function engineInventory(engine: DockerEngine): Promise<HostRuntime[]> {
  const rows = await listContainers(engine);
  return rows
    .map((row): HostRuntime => {
      containerPath(row.Id);
      const name = row.Names[0]?.replace(/^\//, '');
      if (!name) throw new BadGatewayException('Docker 返回无效的容器名称');
      const state = row.State;
      let status: HostRuntime['status'] = 'UNKNOWN';
      if (state === 'restarting') status = 'RESTARTING';
      else if (state === 'dead' || /\(unhealthy\)|^Exited \([1-9]\d*\)/i.test(row.Status))
        status = 'FAILED';
      else if (state === 'running') status = 'RUNNING';
      else if (['exited', 'created', 'paused', 'removing'].includes(state)) status = 'STOPPED';
      return {
        type: 'DOCKER',
        id: row.Id,
        name,
        image: row.Image,
        status,
        active: ['running', 'paused', 'restarting'].includes(state),
        detail: row.Status,
        ...labels(row.Labels),
      };
    })
    .sort((a, b) => a.name.localeCompare(b.name));
}
export async function selectedContainers(
  engine: DockerEngine,
  selector: MonitorSelector,
  runtimeName: string | null,
) {
  const valid = parseMonitorSelector(selector, 'DOCKER', runtimeName);
  const found = (await engineInventory(engine)).filter((item) =>
    matchesRuntimeSelector(item, valid, runtimeName),
  );
  if (found.length > 16) throw Error('单个部署位置最多匹配 16 个容器');
  return found.map(({ id, name }) => ({ id, name }));
}
