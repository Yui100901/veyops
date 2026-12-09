import { dockerAccessFailure, dockerDiagnostic } from '../../infrastructure/docker/diagnostics';
import { dockerEndpointKey } from '../../infrastructure/docker/endpoint';
import { DockerResources } from '../../infrastructure/docker/resources';
import { Injectable } from '@nestjs/common';
import type { DockerEngine } from '../../infrastructure/docker/engine';
import { SshService } from '../../infrastructure/ssh/ssh.service';
import { ServersService } from '../servers/servers.service';
interface Member {
  Id: string;
  Names: string[];
  ImageID: string;
  State: string;
  Status: string;
  Labels?: Record<string, string>;
  Mounts: { Type: string; Name?: string; Destination: string; RW: boolean }[];
  Ports: { IP?: string; PrivatePort: number; PublicPort?: number; Type: string }[];
  NetworkSettings?: {
    Networks?: Record<string, { NetworkID: string; IPAddress: string; GlobalIPv6Address?: string }>;
  };
}
interface Volume {
  Name: string;
  Driver: string;
  Scope: string;
  UsageData?: { Size: number };
}
interface Network {
  Id: string;
  Name: string;
  Driver: string;
  Scope: string;
  IPAM?: { Config?: { Subnet?: string; Gateway?: string }[] };
}
const budget = 500;
export async function resourceReport(engine: DockerEngine) {
  const { ID, ServerVersion } = await new DockerResources(engine).info();
  if (!ID) throw Error('无法读取引擎身份');
  // A failed optional section must never turn an unreadable mount into an unused volume.
  const [containers, networks, volumes] = await Promise.allSettled([
    new DockerResources(engine).containers<Member[]>(
      new URLSearchParams({ all: '1', limit: String(budget + 1) }),
    ),
    new DockerResources(engine).networks<Network[]>(),
    new DockerResources(engine).volumes<{ Volumes: Volume[] | null }>(),
  ]);
  const errors: string[] = [];
  if (containers.status === 'rejected') errors.push('容器清单不可读');
  if (networks.status === 'rejected') errors.push('网络清单不可读');
  if (volumes.status === 'rejected') errors.push('卷清单不可读');
  const members = containers.status === 'fulfilled' ? containers.value : [];
  const nets = networks.status === 'fulfilled' ? networks.value : [];
  const vols = volumes.status === 'fulfilled' ? (volumes.value.Volumes ?? []) : [];
  const complete =
    containers.status === 'fulfilled' &&
    members.length <= budget &&
    members.every((c) => Array.isArray(c.Mounts) && c.NetworkSettings?.Networks != null);
  if (
    containers.status === 'fulfilled' &&
    members.some((c) => !Array.isArray(c.Mounts) || c.NetworkSettings?.Networks == null)
  )
    errors.push('部分容器的挂载或网络信息不可读，引用清单不完整');
  const volumeBytes = new Map<string, number>();
  if (vols.some((v) => v.UsageData?.Size == null || v.UsageData.Size < 0)) {
    try {
      const usage = await new DockerResources(engine).volumeUsage<Volume>();
      for (const v of usage.Volumes ?? []) {
        const size = v.UsageData?.Size;
        if (size !== undefined && Number.isSafeInteger(size) && size >= 0)
          volumeBytes.set(v.Name, size);
      }
    } catch {
      errors.push('卷用量不可读');
    }
  }
  if ([members, nets, vols].some((a) => a.length > budget))
    errors.push('单类最多展示 500 项，当前报告不完整');
  const rows = members.slice(0, budget).map((c) => ({
    id: c.Id,
    name: c.Names[0]?.replace(/^\//, '') ?? c.Id,
    imageId: c.ImageID,
    state: c.State,
    health: /\((healthy|unhealthy|health: starting)\)/.exec(c.Status)?.[1] ?? null,
    project: c.Labels?.['com.docker.compose.project'] ?? null,
    ports: (c.Ports ?? []).map((p) => ({
      ip: p.IP,
      host: p.PublicPort,
      container: p.PrivatePort,
      protocol: p.Type,
    })),
    networks: Object.entries(c.NetworkSettings?.Networks ?? {}).map(([name, n]) => ({
      id: n.NetworkID,
      name,
      ipv4: n.IPAddress,
      ipv6: n.GlobalIPv6Address,
    })),
    mounts: (c.Mounts ?? []).map((m) => ({
      type: m.Type,
      name: m.Name ?? null,
      target: m.Destination,
      writable: m.RW,
    })),
  }));
  const netUsers = new Map<string, string[]>(),
    volUsers = new Map<string, Map<string, boolean>>();
  for (const c of rows) {
    for (const n of c.networks) {
      const users = netUsers.get(n.id) ?? [];
      users.push(c.name);
      netUsers.set(n.id, users);
    }
    for (const m of c.mounts)
      if (m.type === 'volume' && m.name) {
        const users = volUsers.get(m.name) ?? new Map<string, boolean>();
        users.set(c.name, m.writable || users.get(c.name) === true);
        volUsers.set(m.name, users);
      }
  }
  if ((await new DockerResources(engine).info()).ID !== ID)
    throw Error('读取期间 Docker 引擎已变化');
  return {
    engineId: ID,
    version: ServerVersion,
    observedAt: Date.now(),
    errors,
    completeContainerList: complete,
    containers: rows,
    networks: nets.slice(0, budget).map((n) => ({
      id: n.Id,
      name: n.Name,
      driver: n.Driver,
      scope: n.Scope,
      subnets: (n.IPAM?.Config ?? []).map((p) => ({ subnet: p.Subnet, gateway: p.Gateway })),
      containers: netUsers.get(n.Id) ?? [],
    })),
    volumes: vols.slice(0, budget).map((v) => ({
      name: v.Name,
      driver: v.Driver,
      scope: v.Scope,
      bytes:
        v.UsageData && Number.isSafeInteger(v.UsageData.Size) && v.UsageData.Size >= 0
          ? v.UsageData.Size
          : (volumeBytes.get(v.Name) ?? null),
      containers: [...(volUsers.get(v.Name)?.keys() ?? [])],
      consumers: [...(volUsers.get(v.Name) ?? [])].map(([name, writable]) => ({ name, writable })),
    })),
  };
}
@Injectable()
export class DockerResourceReports {
  private readonly shared = new Map<
    string,
    { until: number; result: ReturnType<typeof resourceReport> }
  >();
  constructor(
    private readonly servers: ServersService,
    private readonly ssh: SshService,
  ) {}
  private async forServer(serverId: string) {
    const target = await this.servers.sshTarget(serverId);
    const key = dockerEndpointKey(target);
    const now = Date.now();
    for (const [k, v] of this.shared) if (v.until <= now) this.shared.delete(k);
    let entry = this.shared.get(key);
    if (!entry) {
      const result = this.ssh.withDocker(
        target,
        { timeout: 20, singleConnection: true },
        resourceReport,
      );
      entry = { until: now + 25000, result };
      this.shared.set(key, entry);
      const current = entry;
      void result.then(
        () => {
          current.until = Date.now() + 5000;
        },
        () => {
          if (this.shared.get(key) === current) this.shared.delete(key);
        },
      );
      if (this.shared.size > 96) this.shared.delete(this.shared.keys().next().value!);
    }
    const report = await entry.result;
    if (dockerEndpointKey(await this.servers.sshTarget(serverId)) !== key)
      throw Error('读取期间服务器连接已变化');
    return { serverId, name: target.name, status: report.errors.length ? 'PARTIAL' : 'OK', report };
  }
  async collect(ids: string[]) {
    const rows = [];
    for (let i = 0; i < ids.length; i += 4) {
      const batch = ids.slice(i, i + 4);
      const results = await Promise.allSettled(batch.map((id) => this.forServer(id)));
      for (const [j, r] of results.entries())
        rows.push(
          r.status === 'fulfilled'
            ? r.value
            : {
                serverId: batch[j],
                status: 'UNAVAILABLE',
                errorCode: dockerAccessFailure(r.reason)?.code ?? 'UNAVAILABLE',
                error: dockerDiagnostic(
                  r.reason,
                  '服务器不存在、不可达或当前账号无法读取 Docker。',
                ),
              },
        );
    }
    return { servers: rows };
  }
}
