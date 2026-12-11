import { dockerEndpointKey } from '../../infrastructure/docker/endpoint';
import { dockerLayerSources } from './docker-layer-sources';
import {
  BadRequestException,
  Body,
  Controller,
  Injectable,
  Module,
  Param,
  ParseUUIDPipe,
  Post,
  ServiceUnavailableException,
} from '@nestjs/common';
import {
  ArrayMaxSize,
  ArrayMinSize,
  ArrayUnique,
  IsArray,
  IsString,
  IsUUID,
  MaxLength,
} from 'class-validator';
import { posix } from 'node:path';
import { sql } from 'kysely';
import { DatabaseService } from '../../core/database/database.service';
import { SshService, type SshTarget } from '../../infrastructure/ssh/ssh.service';
import { ArtifactCleanupService } from '../artifacts/artifact-cleanup.service';
import {
  ArtifactPhysicalService,
  type ArtifactPhysical,
} from '../artifacts/artifact-physical.service';
import { Roles } from '../auth/auth.decorators';
import { ServersService } from '../servers/servers.service';
import { shellQuote } from '../pipelines/pipeline.validation';
import { mountDiskScan } from './mount-disk-scan';

type Link = { label: string; href: string };
type Item = {
  kind: 'WORKSPACE' | 'ARTIFACT' | 'IMAGE' | 'SHARED_IMAGE_LAYER';
  label: string;
  path: string | null;
  bytes: number | null;
  reclaimableBytes: number | null;
  links: Link[];
};
type Image = { imageId: string; tags: string[]; logicalBytes: number | null; href: string };
type Report = {
  serverId: string;
  mount: string;
  sampledAt: number;
  observedAt: number;
  status: 'COMPLETE' | 'PARTIAL';
  usedBytes: number | null;
  attributedBytes: number;
  unattributedBytes: number | null;
  verifiedReclaimableBytes: number | null;
  notes: string[];
  items: Item[];
  docker: { images: Image[]; sharedBytes: number | null };
};
type Artifact = { id: string; logicalId: string; physical: ArtifactPhysical };
type Candidate = { item: Item; artifacts: Artifact[] };
type Reading = {
  key?: number;
  image?: string;
  bytes: number;
  ok: boolean;
  single: boolean;
  size: number;
};
type Scan = {
  used: number;
  possibleReflinks: boolean;
  rows: Reading[];
  images: { id: string; tags: string[]; logical: number | null }[];
  notes: string[];
};
type Mount = {
  mount: string;
  mountKey?: string;
  mountId?: string | null;
  deviceId?: string | null;
};
const catalogLimit = 160;
const numberOfBytes = (value: unknown): value is number =>
  typeof value === 'number' && Number.isSafeInteger(value) && value >= 0;
const imageId = (id: unknown): id is string =>
  typeof id === 'string' && /^sha256:[0-9a-f]{64}$/.test(id);
const under = (path: string, parent: string) =>
  path.startsWith(parent === '/' ? '/' : parent + '/');
const imageHref = (serverId: string, id: string) =>
  '#/images?' + new URLSearchParams({ serverId, imageId: id });
const safePath = (path: unknown): path is string =>
  typeof path === 'string' &&
  path.length <= 4096 &&
  posix.isAbsolute(path) &&
  !Array.from(path).some((c) => c.charCodeAt(0) < 32) &&
  posix.normalize(path) === path;

function parseScan(output: string, paths: number): Scan | null {
  const s = JSON.parse(output) as Scan & { changed?: boolean };
  if (s.changed) return null;
  if (
    !numberOfBytes(s.used) ||
    typeof s.possibleReflinks !== 'boolean' ||
    !Array.isArray(s.rows) ||
    s.rows.length > 10000 ||
    !Array.isArray(s.images) ||
    s.images.length > 64 ||
    !Array.isArray(s.notes) ||
    !s.notes.every((n) => typeof n === 'string' && n.length <= 120)
  )
    throw new Error('invalid scan');
  for (const r of s.rows)
    if (
      !numberOfBytes(r.bytes) ||
      !numberOfBytes(r.size) ||
      typeof r.ok !== 'boolean' ||
      typeof r.single !== 'boolean' ||
      !(
        r.image === '*' ||
        imageId(r.image) ||
        (Number.isInteger(r.key) && r.key! >= 0 && r.key! < paths)
      )
    )
      throw new Error('invalid row');
  for (const i of s.images)
    if (
      !imageId(i.id) ||
      !Array.isArray(i.tags) ||
      i.tags.length > 12 ||
      !i.tags.every((t) => typeof t === 'string' && t.length <= 256) ||
      !(i.logical === null || numberOfBytes(i.logical))
    )
      throw new Error('invalid image');
  return s;
}

@Injectable()
export class MountAttributionService {
  private readonly pending = new Map<string, { key: string; result: Promise<Report> }>();
  constructor(
    private readonly database: DatabaseService,
    private readonly servers: ServersService,
    private readonly ssh: SshService,
    private readonly cleanup: ArtifactCleanupService,
    private readonly physical: ArtifactPhysicalService,
  ) {}

  async inspect(serverId: string, mount: string, directoriesOnly = false) {
    if (!safePath(mount)) throw new BadRequestException('请从当前服务器选择挂载点');
    const target = await this.servers.sshTarget(serverId);
    const host = await this.database.db
      .selectFrom('monitor_hosts')
      .select(['metrics_json', 'sampled_at', 'raw_json'])
      .where('server_id', '=', serverId)
      .executeTakeFirst();
    const disk: Mount | undefined = JSON.parse(host?.metrics_json ?? '{}')?.disks?.find(
      (d: Mount) => d.mount === mount,
    );
    if (!disk || !host?.sampled_at)
      throw new BadRequestException('未找到挂载点采样，请刷新服务器监控');
    const key = JSON.stringify([
      mount,
      directoriesOnly,
      disk.mountId,
      disk.deviceId,
      disk.mountKey,
      host.sampled_at,
      dockerEndpointKey(target),
    ]);
    const active = this.pending.get(serverId);
    if (active?.key === key) return active.result;
    if (active || this.pending.size >= 4)
      throw new ServiceUnavailableException('正在进行其他磁盘归因，请稍后重试');
    const result = this.collect(
      target,
      disk,
      host.sampled_at,
      JSON.parse(host.raw_json ?? 'null')?.boot ?? null,
      directoriesOnly,
    ).finally(() => this.pending.delete(serverId));
    this.pending.set(serverId, { key, result });
    return result;
  }

  private async catalog(target: SshTarget, mount: string, notes: Set<string>) {
    const db = this.database.db;
    const fingerprint =
      this.database.client === 'postgres'
        ? sql<string>`cast(inputs_json as jsonb) #>> '{simplified,placement,target,hostKeyFingerprint}'`
        : sql<string>`json_extract(inputs_json,'$.simplified.placement.target.hostKeyFingerprint')`;
    const [workspaces, artifacts] = await Promise.all([
      db
        .selectFrom('execution_flow_runs')
        .select([
          'id',
          'project_id',
          'flow_name',
          'task_id',
          'workspace_path',
          fingerprint.as('fingerprint'),
        ])
        .where('execution_server_id', '=', target.id)
        .where('workspace_path', 'is not', null)
        .where('workspace_cleaned_at', 'is', null)
        .where('deleted_at', 'is', null)
        .orderBy('created_at', 'desc')
        .orderBy('id')
        .limit(catalogLimit + 1)
        .execute(),
      db
        .selectFrom('artifacts')
        .select(['id', 'project_id', 'logical_artifact_id', 'artifact_name', 'physical_json'])
        .where('server_id', '=', target.id)
        .where('physical_json', 'is not', null)
        .where('lifecycle_state', '!=', 'DELETED')
        .orderBy('created_at', 'desc')
        .orderBy('id')
        .limit(catalogLimit + 1)
        .execute(),
    ]);
    if (workspaces.length > catalogLimit || artifacts.length > catalogLimit)
      notes.add('登记对象超过本次查询上限，显示最近的记录');
    const map = new Map<string, Candidate>();
    function add(
      path: string,
      kind: Item['kind'],
      label: string,
      links: Link[],
      artifact?: Artifact,
    ) {
      if (typeof path === 'string' && path !== '/') path = path.replace(/\/+$/, '');
      if (!safePath(path)) {
        notes.add('部分登记路径不能核实');
        return;
      }
      if (path === mount) {
        notes.add('登记路径覆盖整个挂载点，已跳过遍历');
        return;
      }
      if (!under(path, mount)) return;
      let c = map.get(path);
      if (!c) {
        c = {
          item: { kind, label, path, bytes: null, reclaimableBytes: null, links: [] },
          artifacts: [],
        };
        map.set(path, c);
      }
      for (const link of links)
        if (!c.item.links.some((existing) => existing.href === link.href)) c.item.links.push(link);
      if (artifact) c.artifacts.push(artifact);
    }
    for (const r of workspaces.slice(0, catalogLimit)) {
      if (!r.workspace_path) continue;
      if (!r.fingerprint || r.fingerprint !== target.hostKeyFingerprint) {
        notes.add('部分工作区缺少当前主机的身份凭证');
        continue;
      }
      const href = r.task_id
        ? '#/tasks/' + encodeURIComponent(r.task_id)
        : '#/projects/' +
          encodeURIComponent(r.project_id) +
          '/execution-graph?run=' +
          encodeURIComponent(r.id);
      add(r.workspace_path, 'WORKSPACE', r.flow_name, [
        { label: '执行记录 · ' + r.flow_name, href },
      ]);
    }
    const imageLinks = new Map<string, Link[]>();
    for (const a of artifacts.slice(0, catalogLimit)) {
      let p: ArtifactPhysical;
      try {
        p = JSON.parse(a.physical_json!);
        if (!p || p.serverId !== target.id) continue;
      } catch {
        notes.add('部分产物登记缺少实物信息');
        continue;
      }
      if (!p.hostKeyFingerprint || p.hostKeyFingerprint !== target.hostKeyFingerprint) {
        notes.add('部分产物登记的主机身份已变更');
        continue;
      }
      const logicalId = a.logical_artifact_id ?? a.id;
      const label = a.artifact_name || a.id;
      const link = {
        label: '产物 · ' + label,
        href:
          '#/projects/' +
          encodeURIComponent(a.project_id) +
          '/artifacts?artifactId=' +
          encodeURIComponent(logicalId),
      };
      if (p.location === 'SERVER_PATH' && p.path)
        add(p.path, 'ARTIFACT', label, [link], { id: a.id, logicalId, physical: p });
      else if (p.location === 'DOCKER_ENGINE' && p.imageId)
        imageLinks.set(p.imageId, [...(imageLinks.get(p.imageId) ?? []), link]);
    }
    return { candidates: [...map.values()], imageLinks };
  }

  private readonly reclaimChecks = new Set<string>();

  async checkReclaim(serverId: string, mount: string, instances: string[]) {
    if (!safePath(mount)) throw new BadRequestException('挂载路径无效');
    if (this.reclaimChecks.has(serverId) || this.reclaimChecks.size >= 4)
      throw new ServiceUnavailableException('正在核实回收条件');
    this.reclaimChecks.add(serverId);
    try {
      const target = await this.servers.sshTarget(serverId);
      const { candidates } = await this.catalog(target, mount, new Set());
      const selected = candidates.filter(({ item, artifacts }) => {
        const a = artifacts[0];
        return (
          a &&
          artifacts.length === 1 &&
          item.kind === 'ARTIFACT' &&
          instances.includes(a.id) &&
          a.physical.owner === 'MANAGED' &&
          a.physical.kind === 'FILE' &&
          a.physical.sizeBytes !== undefined &&
          a.physical.sizeBytes <= 2 * 1024 * 1024
        );
      });
      if (!selected.length) return [];
      const plan = await this.cleanup.preview(
        selected.map(({ artifacts: [a] }) => ({
          artifactId: a.logicalId,
          instanceId: a.id,
        })),
      );
      const results = [];
      const signal = AbortSignal.timeout(12000);
      for (const {
        item,
        artifacts: [a],
      } of selected) {
        if (signal.aborted) break;
        const entry = plan.instances.find((i) => i.instanceId === a.id);
        if (!entry) continue;
        const state =
          entry.eligible && entry.action === 'REMOVE'
            ? (await this.physical.verify(a.physical, target, signal)).status
            : 'PROTECTED';
        results.push({ id: a.id, path: item.path, size: a.physical.sizeBytes, state });
      }
      if (dockerEndpointKey(await this.servers.sshTarget(serverId)) !== dockerEndpointKey(target))
        throw new BadRequestException('核对期间服务器身份已变化');
      return results;
    } finally {
      this.reclaimChecks.delete(serverId);
    }
  }

  private async collect(
    target: SshTarget,
    disk: Mount,
    sampledAt: number,
    boot: string | null,
    directoriesOnly: boolean,
  ): Promise<Report> {
    const notes = new Set<string>();
    const report: Report = {
      serverId: target.id,
      mount: disk.mount,
      sampledAt,
      observedAt: Date.now(),
      status: 'PARTIAL',
      usedBytes: null,
      attributedBytes: 0,
      unattributedBytes: null,
      verifiedReclaimableBytes: null,
      notes: [],
      items: [],
      docker: { images: [], sharedBytes: null },
    };
    if (!disk.mountId || !disk.deviceId || !boot) {
      report.notes = ['采样尚无挂载身份，请先刷新监控'];
      return report;
    }
    if (!target.credentialId || !target.hostKeyFingerprint) {
      report.notes = ['服务器缺少可用 SSH 身份'];
      return report;
    }
    const { candidates, imageLinks } = await this.catalog(target, disk.mount, notes);
    const paths: string[] = [];
    let pathBytes = 0;
    for (const c of candidates) {
      pathBytes += Buffer.byteLength(JSON.stringify(c.item.path)) + 1;
      if (pathBytes > 48 * 1024) {
        notes.add('登记路径超出单次读取上限');
        break;
      }
      paths.push(c.item.path!);
    }
    const signal = AbortSignal.timeout(22_000);
    const args = JSON.stringify({
      mount: disk.mount,
      id: disk.mountId,
      mountKey: disk.mountKey,
      device: disk.deviceId,
      boot,
      paths,
      registeredImages: !directoriesOnly && imageLinks.size > 0,
    });
    let scan: Scan | null;
    try {
      let metadata = null;
      try {
        if (!directoriesOnly)
          metadata = await this.ssh.withDocker(
            target,
            { timeout: 4, signal, singleConnection: true },
            dockerLayerSources,
          );
      } catch {
        notes.add('本次无法读取 Docker 镜像层信息');
      }
      const response = await this.ssh.execute(
        target,
        'exec python3 -I -S -c ' + shellQuote(mountDiskScan) + ' ' + shellQuote(args),
        { timeout: 16, signal, captureStdout: true, stdin: JSON.stringify(metadata) },
      );
      if (response.exitCode !== 0 || response.signal) throw new Error('scan unavailable');
      scan = parseScan(response.stdout ?? '', paths.length);
    } catch {
      report.notes = ['只读归因未完成：主机离线、缺少 Python 3 或达到时限'];
      return report;
    }
    if (!scan) {
      report.notes = ['挂载点或服务器自采样后已经变化，请先刷新监控'];
      return report;
    }
    scan.notes.forEach((n) => notes.add(n));
    report.usedBytes = scan.used;
    report.docker.images = scan.images.map((i) => ({
      imageId: i.id,
      tags: i.tags,
      logicalBytes: i.logical,
      href: imageHref(target.id, i.id),
    }));
    const byImage = new Map<string, Item>();
    const recovery: { candidate: Candidate; bytes: number }[] = [];
    for (const r of scan.rows) {
      report.attributedBytes += r.bytes;
      if (r.key !== undefined) {
        const c = candidates[r.key];
        c.item.bytes = r.ok || r.bytes ? r.bytes : null;
        report.items.push(c.item);
        const artifact = c.artifacts[0];
        if (
          r.ok &&
          !scan.possibleReflinks &&
          r.single &&
          r.size <= 2 * 1024 * 1024 &&
          c.item.kind === 'ARTIFACT' &&
          c.artifacts.length === 1 &&
          artifact.physical.kind === 'FILE' &&
          artifact.physical.owner === 'MANAGED' &&
          artifact.physical.sizeBytes === r.size &&
          !paths.some((p) => under(c.item.path!, p) || under(p, c.item.path!))
        )
          recovery.push({ candidate: c, bytes: r.bytes });
      } else if (r.image) {
        let item = byImage.get(r.image);
        if (!item) {
          const image = report.docker.images.find((i) => i.imageId === r.image);
          item = {
            kind: r.image === '*' ? 'SHARED_IMAGE_LAYER' : 'IMAGE',
            label: r.image === '*' ? '共享镜像层' : (image?.tags[0] ?? r.image),
            path: null,
            bytes: null,
            reclaimableBytes: null,
            links: image
              ? [{ label: '查看镜像', href: image.href }, ...(imageLinks.get(r.image) ?? [])]
              : [],
          };
          byImage.set(r.image, item);
        }
        if (r.ok || r.bytes) item.bytes = (item.bytes ?? 0) + r.bytes;
      }
    }
    report.items.push(...byImage.values());
    report.docker.sharedBytes = byImage.get('*')?.bytes ?? null;
    // A logical Docker image size, a busy workspace, and a registered size are not independently reclaimable.
    // Report only verified, singly linked files that the platform cleanup planner would physically remove.
    if (recovery.length) {
      try {
        const limited = recovery.slice(0, 8);
        if (limited.length < recovery.length) notes.add('部分文件超出回收条件核实上限');
        const preview = await this.cleanup.preview(
          limited.map(
            ({
              candidate: {
                artifacts: [a],
              },
            }) => ({ artifactId: a.logicalId, instanceId: a.id }),
          ),
        );
        for (const { candidate, bytes } of limited) {
          if (signal.aborted) {
            notes.add('回收条件核实达到时限');
            break;
          }
          const a = candidate.artifacts[0];
          const eligible = preview.instances.find((i) => i.instanceId === a.id);
          if (!eligible?.eligible || eligible.action !== 'REMOVE') {
            candidate.item.reclaimableBytes = 0;
            continue;
          }
          const verification = await this.physical.verify(a.physical, target, signal);
          if (verification.status === 'AVAILABLE') {
            candidate.item.reclaimableBytes = bytes;
            report.verifiedReclaimableBytes = (report.verifiedReclaimableBytes ?? 0) + bytes;
          } else notes.add('部分产物的实物身份或内容无法核实');
        }
      } catch {
        notes.add('部分产物无法核实回收条件');
      }
    }
    const current = await this.servers.sshTarget(target.id);
    if (dockerEndpointKey(current) !== dockerEndpointKey(target))
      throw new BadRequestException('核对期间服务器身份已变化，请重新采样');
    if (scan.possibleReflinks && report.attributedBytes)
      notes.add('文件系统可能在不同文件之间共享数据块，无法从逐项分配量推算剩余物理占用');
    else if (report.attributedBytes <= scan.used)
      report.unattributedBytes = scan.used - report.attributedBytes;
    else notes.add('挂载空间与对象采样不一致，无法估算剩余占用');
    report.items.sort((a, b) => (b.bytes ?? -1) - (a.bytes ?? -1));
    report.status = notes.size ? 'PARTIAL' : 'COMPLETE';
    report.notes = [...notes];
    return report;
  }
}

class AttributionInput {
  @IsString() @MaxLength(4096) mount!: string;
}
class ReclaimCheckInput extends AttributionInput {
  @IsArray()
  @ArrayMinSize(1)
  @ArrayMaxSize(8)
  @ArrayUnique()
  @IsUUID('all', { each: true })
  instances!: string[];
}
@Controller('monitoring/servers/:id/capacity')
class MountAttributionController {
  constructor(private readonly service: MountAttributionService) {}
  @Roles('ADMIN', 'OPERATOR')
  @Post('reclaim-check')
  reclaim(@Param('id', ParseUUIDPipe) id: string, @Body() dto: ReclaimCheckInput) {
    return this.service.checkReclaim(id, dto.mount, dto.instances);
  }
  @Roles('ADMIN', 'OPERATOR')
  @Post('directories')
  directories(@Param('id', ParseUUIDPipe) id: string, @Body() dto: AttributionInput) {
    return this.service.inspect(id, dto.mount, true);
  }
  @Roles('ADMIN', 'OPERATOR')
  @Post('attribution')
  inspect(@Param('id', ParseUUIDPipe) id: string, @Body() dto: AttributionInput) {
    return this.service.inspect(id, dto.mount);
  }
}
@Module({ providers: [MountAttributionService], controllers: [MountAttributionController] })
export class MountAttributionModule {}
