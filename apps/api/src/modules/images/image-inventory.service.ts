import { DockerResources } from '../../infrastructure/docker/resources';
import { imageDetail } from './image-detail';
import { ConflictException, Injectable, ServiceUnavailableException } from '@nestjs/common';
import { DatabaseService } from '../../core/database/database.service';
import { SshService, type SshTarget } from '../../infrastructure/ssh/ssh.service';
import { ServersService } from '../servers/servers.service';
import type { ArtifactPhysical } from '../artifacts/artifact-physical.service';

export interface InventoryImage {
  imageId: string;
  tags: string[];
  digests: string[];
  size: string;
  createdAt: string;
}

interface ArtifactLink {
  artifactId: string;
  definitionId: string | null;
  projectId: string;
  projectName: string;
  name: string;
  reference: string;
  match: 'IDENTITY' | 'TAG_CHANGED';
  relation: 'REGISTERED' | 'MATCHING_REFERENCE';
}

const digestPattern = /^sha256:[a-f0-9]{64}$/;
export interface EngineImage {
  Id: string;
  RepoTags: string[] | null;
  RepoDigests: string[] | null;
  Size: number;
  Created: number;
}
export function inventoryImages(rows: EngineImage[]): InventoryImage[] {
  return rows.map((row) => {
    if (!digestPattern.test(row.Id) || !Number.isSafeInteger(row.Size) || row.Size < 0)
      throw Error('镜像清单格式无效');
    const tags = (row.RepoTags ?? []).filter((t) => t !== '<none>:<none>');
    const digests = (row.RepoDigests ?? []).filter((d) => d !== '<none>@<none>');
    return {
      imageId: row.Id,
      tags,
      digests,
      size:
        Intl.NumberFormat('en', { notation: 'compact', maximumFractionDigits: 2 }).format(
          row.Size,
        ) + 'B',
      createdAt: new Date(row.Created * 1000).toISOString(),
    };
  });
}

function canonicalTag(value: string) {
  const ref = value.replace(/^(?:index\.docker\.io|registry-1\.docker\.io|docker\.io)\//, '');
  const path = /^library\/[^/]+$/.test(ref) ? ref.slice(8) : ref;
  return path.lastIndexOf(':') > path.lastIndexOf('/') || path.includes('@')
    ? path
    : path + ':latest';
}

@Injectable()
export class ImageInventoryService {
  private readonly pending = new Map<string, ReturnType<ImageInventoryService['observe']>>();
  constructor(
    private readonly database: DatabaseService,
    private readonly servers: ServersService,
    private readonly ssh: SshService,
  ) {}

  async detail(serverId: string, id: string) {
    if (!digestPattern.test(id)) throw new ConflictException('请选择完整的镜像 ID');
    const target = await this.servers.get(serverId);
    return this.ssh.withDocker(target, { timeout: 20 }, (engine) => imageDetail(engine, id));
  }

  private async observe(server: SshTarget, endpoint: string) {
    const observedAt = Date.now();
    let items: InventoryImage[];
    try {
      items = await this.ssh.withDocker(server, { timeout: 25 }, async (engine) =>
        inventoryImages(await new DockerResources(engine).images<EngineImage[]>()),
      );
    } catch {
      const previous = await this.database.db
        .selectFrom('server_image_inventories')
        .selectAll()
        .where('server_id', '=', server.id)
        .where('endpoint', '=', endpoint)
        .executeTakeFirst();
      return {
        serverId: server.id,
        observedAt: previous?.observed_at ?? null,
        stale: true,
        error: '无法获取当前镜像清单，请检查 SSH 连接、Docker 服务和账号权限。',
        items: previous ? (JSON.parse(previous.images_json) as InventoryImage[]) : [],
      };
    }
    const row = {
      server_id: server.id,
      endpoint,
      observed_at: observedAt,
      images_json: JSON.stringify(items),
    };
    await this.database.db
      .insertInto('server_image_inventories')
      .values(row)
      .onConflict((oc) =>
        oc
          .column('server_id')
          .doUpdateSet(row)
          .where('server_image_inventories.observed_at', '<=', observedAt),
      )
      .execute();
    return { serverId: server.id, observedAt, stale: false, items };
  }

  private async scan(serverId: string) {
    const server = await this.servers.get(serverId);
    const endpoint = JSON.stringify([
      server.id,
      server.host,
      server.port,
      server.username,
      server.hostKeyFingerprint,
      server.credentialId,
      server.dockerSocketPath,
    ]);
    let request = this.pending.get(endpoint);
    if (!request) {
      request = this.observe(server, endpoint).finally(() => this.pending.delete(endpoint));
      this.pending.set(endpoint, request);
    }
    return request;
  }

  private activeArtifacts() {
    return this.database.db
      .selectFrom('artifacts as a')
      .innerJoin('projects as p', 'p.id', 'a.project_id')
      .leftJoin('project_artifact_definitions as d', 'a.artifact_definition_id', 'd.id')
      .where('a.artifact_type', '=', 'DOCKER_IMAGE')
      .where('a.pruned_at', 'is', null)
      .where('a.lifecycle_state', '!=', 'DELETED')
      .select([
        'a.id',
        'a.logical_artifact_id',
        'a.server_id',
        'a.project_id',
        'a.artifact_name',
        'a.artifact_definition_id',
        'p.name as projectName',
        'p.deleted_at as projectDeletedAt',
        'a.temporary_root_id',
        'a.storage_key',
        'a.physical_json',
        'd.name',
        'a.storage_type',
        'a.image_repository',
        'a.image_digest',
        'a.archive_image_id',
      ]);
  }

  async afterRegistration(serverId: string) {
    // A parallel page refresh may have started before the newly registered tag existed.
    const server = await this.servers.get(serverId);
    const endpoint = JSON.stringify([
      server.id,
      server.host,
      server.port,
      server.username,
      server.hostKeyFingerprint,
      server.credentialId,
      server.dockerSocketPath,
    ]);
    await this.pending.get(endpoint);
    await this.scan(serverId);
  }

  private async inspect(serverId: string) {
    const scan = await this.scan(serverId);
    const { items, protectedIds, reservedTags } = await this.linkArtifacts(serverId, scan.items);
    return { inventory: { ...scan, items }, protectedIds, reservedTags };
  }

  private async linkArtifacts<T extends Pick<InventoryImage, 'imageId' | 'tags' | 'digests'>>(
    serverId: string,
    items: T[],
  ) {
    const refs = await this.activeArtifacts()
      .where('a.server_id', '=', serverId)
      .where('a.storage_type', '=', 'REMOTE_IMAGE')
      .execute();
    // One repository digest can be advertised by multiple local platform images.
    const byReference = new Map<string, { image: T; reference: string }[]>();
    for (const image of items) {
      for (const reference of [...image.tags, ...image.digests]) {
        const key = canonicalTag(reference);
        const hits = byReference.get(key) ?? [];
        hits.push({ image, reference });
        byReference.set(key, hits);
      }
    }
    const identities = [
      ...new Set(
        items.flatMap((image) => [image.imageId, ...image.digests.map((d) => d.split('@')[1]!)]),
      ),
    ];
    for (let index = 0; index < identities.length; index += 200) {
      const chunk = identities.slice(index, index + 200);
      refs.push(
        ...(await this.activeArtifacts()
          .where('a.image_digest', 'in', chunk)
          .where('a.storage_type', 'in', ['REMOTE_IMAGE', 'REGISTRY_IMAGE'])
          .where('p.deleted_at', 'is', null)
          .where('a.temporary_root_id', 'is', null)
          .execute()),
      );
    }
    const protectedIds = new Set<string>();
    const reservedTags = new Set<string>();
    const links = new Map(items.map((image) => [image.imageId, new Map<string, ArtifactLink>()]));
    for (const row of new Map(refs.map((r) => [r.id, r])).values()) {
      const local = row.server_id === serverId && row.storage_type === 'REMOTE_IMAGE';
      const original = canonicalTag(row.storage_key);
      if (local) {
        reservedTags.add(original);
        // A lost or replaced tag does not release a registered local image for deletion.
        for (const id of [row.image_digest, row.archive_image_id]) {
          if (id) protectedIds.add(id);
        }
      }
      const physical: ArtifactPhysical | null = row.physical_json
        ? JSON.parse(row.physical_json)
        : null;
      const published = physical?.publishedImage?.reference;
      const registeredRefs = new Set([original]);
      if (typeof published === 'string') registeredRefs.add(canonicalTag(published));
      for (const key of registeredRefs) {
        for (const { image, reference } of byReference.get(key) ?? []) {
          const identity =
            row.storage_type === 'REGISTRY_IMAGE'
              ? reference.endsWith('@' + row.image_digest)
              : image.imageId === (row.image_digest ?? row.archive_image_id);
          const registered = local && key === original;
          if (!identity && !registered) continue;
          protectedIds.add(image.imageId);
          if (row.projectDeletedAt !== null || row.temporary_root_id !== null) continue;
          const artifactId = row.logical_artifact_id ?? row.id;
          const versions = links.get(image.imageId)!;
          const previous = versions.get(artifactId);
          if (
            previous?.match === 'IDENTITY' &&
            (!registered || !identity || previous.relation === 'REGISTERED')
          )
            continue;
          versions.set(artifactId, {
            artifactId,
            definitionId: row.artifact_definition_id,
            projectId: row.project_id,
            projectName: row.projectName,
            name: row.name ?? row.artifact_name ?? row.image_repository ?? artifactId,
            reference,
            match: identity ? 'IDENTITY' : 'TAG_CHANGED',
            relation: registered ? 'REGISTERED' : 'MATCHING_REFERENCE',
          });
        }
      }
    }
    return {
      items: items.map((image) => ({
        ...image,
        artifacts: [...links.get(image.imageId)!.values()],
      })),
      protectedIds,
      reservedTags,
    };
  }

  async refresh(serverId: string) {
    return (await this.inspect(serverId)).inventory;
  }

  async artifactProtection(
    serverId: string,
    images: Pick<InventoryImage, 'imageId' | 'tags' | 'digests'>[],
  ) {
    const { items, protectedIds } = await this.linkArtifacts(serverId, images);
    return new Map(
      items
        .filter((i) => protectedIds.has(i.imageId))
        .map((i) => [
          i.imageId,
          i.artifacts.length
            ? i.artifacts.map((a) => a.projectName + ' / ' + a.name)
            : ['历史产物或保留策略'],
        ]),
    );
  }

  async protectedIds(serverId: string) {
    const { inventory, protectedIds } = await this.inspect(serverId);
    if (inventory.stale) throw new ServiceUnavailableException(inventory.error);
    return protectedIds;
  }
  async assertRemovable(serverId: string, imageId: string) {
    const { inventory, protectedIds } = await this.inspect(serverId);
    if (inventory.stale) throw new ServiceUnavailableException(inventory.error);
    const image = inventory.items.find((i) => i.imageId === imageId);
    if (!image) throw new ConflictException('镜像已不存在，请刷新清单');
    if (protectedIds.has(imageId))
      throw new ConflictException(
        image.artifacts.length
          ? '该镜像与已登记产物关联，请从产物详情管理'
          : '该镜像 ID 或标签受现有产物实物记录保护，无法删除',
      );
  }

  async assertTagWritable(serverId: string, reference: string) {
    if (reference.includes('@')) return;
    const tag = canonicalTag(reference);
    const { inventory, protectedIds, reservedTags } = await this.inspect(serverId);
    if (inventory.stale) throw new ServiceUnavailableException(inventory.error);
    if (
      inventory.items.some(
        (i) => i.tags.some((t) => canonicalTag(t) === tag) && protectedIds.has(i.imageId),
      )
    )
      throw new ConflictException('目标标签关联已登记产物，请从产物详情管理');
    if (reservedTags.has(tag))
      throw new ConflictException('目标标签已登记为项目产物，请从产物详情管理');
  }

  async importTagConflicts(serverId: string, images: { imageId: string; tags: string[] }[]) {
    const { inventory, reservedTags, protectedIds } = await this.inspect(serverId);
    if (inventory.stale) throw new ServiceUnavailableException(inventory.error);
    const current = new Map(
      inventory.items.flatMap((image) =>
        image.tags.map((reference) => [canonicalTag(reference), image.imageId] as const),
      ),
    );
    const conflicts: string[] = [];
    for (const image of images) {
      for (const reference of image.tags) {
        const tag = canonicalTag(reference);
        const previous = current.get(tag);
        if (reservedTags.has(tag) || (previous && protectedIds.has(previous))) {
          conflicts.push(`标签 ${reference} 关联已登记产物，请从产物详情管理。`);
        } else if (previous && previous !== image.imageId) {
          conflicts.push(`标签 ${reference} 在目标服务器上已指向其他镜像。`);
        }
      }
    }
    return conflicts;
  }
}
