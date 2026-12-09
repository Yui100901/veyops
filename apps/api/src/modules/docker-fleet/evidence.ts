import { Body, Controller, Injectable, Post, Req } from '@nestjs/common';
import {
  ArrayMaxSize,
  ArrayMinSize,
  ArrayUnique,
  IsArray,
  IsBoolean,
  IsOptional,
  IsUUID,
  Matches,
} from 'class-validator';
import { DatabaseService } from '../../core/database/database.service';
import { SshService } from '../../infrastructure/ssh/ssh.service';
import { ServersService } from '../servers/servers.service';
import { RegistriesService } from '../registries/registries.service';
import { checkRegistryConnection } from '../registries/registry-connection';
import { DockerResourceReports } from '../images/docker-resource-report';
import { RuntimeServices } from '../service-logs/runtime-services.service';
import { layerEvidence } from '../../infrastructure/docker/fleet-diagnostics';
import type { AuthRequest } from '../auth/auth.guard';
import type { Role } from '../auth/auth.decorators';
class EvidenceInput {
  @IsArray()
  @ArrayMinSize(1)
  @ArrayMaxSize(20)
  @ArrayUnique()
  @IsUUID('all', { each: true })
  serverIds!: string[];
  @IsOptional() @IsUUID() registryId?: string;
  @IsOptional() @Matches(/^sha256:[a-f0-9]{64}$/) imageId?: string;
  @IsOptional() @Matches(/^[a-f0-9]{64}$/) containerId?: string;
  @IsOptional() @IsBoolean() logs?: boolean;
}
export function nearby(lines: string[]) {
  const selected = new Set<number>();
  for (const [i, l] of lines.entries())
    if (/error|exception|failed|fatal|warn|错误|失败/i.test(l))
      for (const j of [i - 1, i, i + 1]) if (lines[j] !== undefined) selected.add(j);
  return [...selected]
    .sort((a, b) => a - b)
    .slice(0, 10)
    .map((i) => ({ line: i + 1, text: lines[i].slice(0, 512) }));
}
class ShortCache<T> {
  private entries = new Map<string, { until: number; value: Promise<T> }>();
  get(key: string, run: () => Promise<T>) {
    const old = this.entries.get(key);
    if (old && old.until > Date.now()) return old.value;
    const entry = { until: Date.now() + 30000, value: run() };
    this.entries.set(key, entry);
    void entry.value.then(
      () => {
        entry.until = Date.now() + 5000;
      },
      () => {
        if (this.entries.get(key) === entry) this.entries.delete(key);
      },
    );
    if (this.entries.size > 80) this.entries.delete(this.entries.keys().next().value!);
    return entry.value;
  }
}
@Injectable()
export class FleetEvidence {
  private layers = new ShortCache<Awaited<ReturnType<typeof layerEvidence>>>();
  private registries = new ShortCache<
    Awaited<ReturnType<typeof checkRegistryConnection>> & { at: number }
  >();
  constructor(
    private readonly db: DatabaseService,
    private readonly ssh: SshService,
    private readonly servers: ServersService,
    private readonly registry: RegistriesService,
    private readonly reports: DockerResourceReports,
    private readonly runtime: RuntimeServices,
  ) {}
  async report(v: EvidenceInput, role: Role) {
    const result = await this.reports.collect(v.serverIds);
    const registry = v.registryId
      ? await (async () => {
          const at = Date.now();
          try {
            const conn = await this.registry.connection(v.registryId!);
            const registry = await this.db.db
              .selectFrom('registries as r')
              .leftJoin('credentials as c', 'c.id', 'r.credential_id')
              .select(['r.cache_revision', 'c.nonce'])
              .where('r.id', '=', v.registryId!)
              .executeTakeFirstOrThrow();
            const evidence = await this.registries.get(
              JSON.stringify([v.registryId, conn.address, registry.cache_revision, registry.nonce]),
              async () => ({
                ...(await checkRegistryConnection(conn.address, conn.login)),
                at: Date.now(),
              }),
            );
            return { source: '管理端 → Registry', ...evidence };
          } catch {
            return {
              source: '管理端 → Registry',
              at,
              success: false,
              authenticated: false,
              message: '无法读取 Registry 或凭据',
            };
          }
        })()
      : undefined;
    const hosts = [];
    for (let i = 0; i < result.servers.length; i += 3) {
      const chunk = await Promise.all(
        result.servers
          .slice(i, i + 3)
          .map(async (row) => {
            const host = await this.db.db
              .selectFrom('monitor_hosts')
              .select(['enabled', 'attempt_at', 'sampled_at', 'failures'])
              .where('server_id', '=', row.serverId)
              .executeTakeFirst();
            const hostObservation = {
              source: '主机监控采样',
              at: host?.sampled_at ?? null,
              status: !host?.enabled
                ? '未采集'
                : host.failures
                  ? '最近采样失败'
                  : host.sampled_at
                    ? '可读'
                    : '未知',
            };
            if (!('report' in row) || !row.report) return { ...row, hostObservation };
            const rep = row.report;
            const targets = rep.containers
              .slice()
              .sort((a, b) => Number(b.id === v.containerId) - Number(a.id === v.containerId));
            const t = await this.servers.get(row.serverId);
            const layer = await this.layers
              .get(
                JSON.stringify([
                  t.id,
                  t.updatedAt,
                  t.dockerSocketPath,
                  rep.engineId,
                  v.imageId,
                  v.containerId,
                ]),
                () =>
                  this.ssh.withDocker(t, { timeout: 20 }, (e) =>
                    layerEvidence(
                      e,
                      v.imageId,
                      targets.map((c) => c.id),
                    ),
                  ),
              )
              .catch(() => null);
            const logs = [];
            if (v.logs && i < 3)
              for (const c of targets.slice(0, 2)) {
                try {
                  const sample = await this.runtime.tail(row.serverId, 'DOCKER', c.id, 20, role);
                  logs.push({
                    containerId: c.id,
                    at: sample.observedAt,
                    source: '容器日志',
                    matches: nearby(sample.lines),
                  });
                } catch {
                  logs.push({
                    containerId: c.id,
                    at: Date.now(),
                    source: '容器日志',
                    error: '不可读',
                  });
                }
              }
            const matching = layer?.engine === rep.engineId ? layer : null;
            const sizes = new Map(matching?.volumes.map((v) => [v.name, v.bytes]));
            return {
              ...row,
              report: {
                ...rep,
                volumes: rep.volumes.map((v) => ({
                  ...v,
                  bytes: v.bytes ?? sizes.get(v.name) ?? null,
                })),
              },
              hostObservation,
              layer: matching,
              logs,
            };
          })
          .map((p) => p.catch(() => null)),
      );
      for (const [j, h] of chunk.entries())
        hosts.push(
          h ?? { serverId: result.servers[i + j].serverId, error: '主机关联证据暂不可读' },
        );
    }
    return {
      servers: hosts,
      registry,
      budget:
        '每台最多 24 个镜像、16 个容器重启计数。勾选时最多采样前 3 台各 2 个容器的最近 20 行日志。',
    };
  }
}
@Controller('docker-evidence')
export class EvidenceController {
  constructor(private readonly service: FleetEvidence) {}
  @Post() report(@Body() v: EvidenceInput, @Req() req: AuthRequest) {
    return this.service.report(v, req.user.role);
  }
}
