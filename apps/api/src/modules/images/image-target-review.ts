import { ConflictException, Injectable, ServiceUnavailableException } from '@nestjs/common';
import { createHash } from 'node:crypto';
import type { DockerEngine } from '../../infrastructure/docker/engine';
import { fleetInventory } from '../../infrastructure/docker/fleet-inventory';
import { inspectImage } from '../../infrastructure/docker/images';
import { DockerResources } from '../../infrastructure/docker/resources';
import { SshService, type SshTarget } from '../../infrastructure/ssh/ssh.service';
import { FleetProtection } from '../docker-fleet/protection';
import { ImageInventoryService } from './image-inventory.service';
import { type ImageOperationDto, type operationSelections } from './image-operation.dto';

const digest = (data: unknown) => createHash('sha256').update(JSON.stringify(data)).digest('hex');
export function imageEndpoint(t: SshTarget) {
  return digest([
    t.id,
    t.host,
    t.port,
    t.username,
    t.hostKeyFingerprint,
    t.credentialId,
    t.credentialNonce,
    t.dockerSocketPath ?? '/var/run/docker.sock',
  ]);
}

type Selection = ReturnType<typeof operationSelections>[number];
interface DeleteItem {
  serverId: string;
  imageId: string;
  reference: string;
  tags: string[];
  digests: string[];
  reasons: string[];
  identity: string;
}
@Injectable()
export class ImageTargetReview {
  constructor(
    private readonly ssh: SshService,
    private readonly inventory: ImageInventoryService,
    private readonly protection: FleetProtection,
  ) {}

  async deletions(engine: DockerEngine, target: SshTarget, selected: Selection[]) {
    const wanted = new Set(selected.map((s) => s.imageId));
    const rows = (await fleetInventory(engine, true)).filter((r) => wanted.has(r.name));
    const artifacts = await this.inventory.artifactProtection(
      target.id,
      rows.map((r) => ({
        imageId: r.name,
        tags: r.tags,
        digests: r.digests ?? [],
      })),
    );
    const protectedRows = await this.protection.annotate(target.id, rows, artifacts);
    const result: DeleteItem[] = [];
    for (const s of selected) {
      const row = protectedRows.find((r) => r.name === s.imageId);
      const reasons = row ? [...row.refs] : ['镜像已不存在'];
      if (row && (await inspectImage(engine, s.reference))?.Id !== s.imageId)
        reasons.push('所选标签已改指或不存在');
      result.push({
        serverId: target.id,
        imageId: s.imageId!,
        reference: s.reference,
        tags: row?.tags ?? [],
        digests: row?.digests ?? [],
        reasons,
        identity: row?.identity ?? '',
      });
    }
    return result;
  }

  async capture(dto: ImageOperationDto, selected: Selection[], targets: SshTarget[]) {
    const sourceIds = new Set(selected.map((s) => s.serverId));
    const engines = targets.filter((t) => dto.operation !== 'EXPORT' || sourceIds.has(t.id));
    const engineIds: Record<string, string> = {};
    const items: DeleteItem[] = [];
    for (let i = 0; i < engines.length; i += 4) {
      const groups = await Promise.all(
        engines.slice(i, i + 4).map(async (t) => {
          try {
            return await this.ssh.withDocker(
              t,
              { timeout: 30, singleConnection: dto.operation === 'DELETE' },
              async (engine) => {
                const api = new DockerResources(engine);
                engineIds[t.id] = await api.identity();
                if (dto.operation !== 'DELETE') return [];
                const rows = await this.deletions(
                  engine,
                  t,
                  selected.filter((s) => s.serverId === t.id),
                );
                if ((await api.identity()) !== engineIds[t.id])
                  throw new ConflictException('Docker 引擎已变化');
                return rows;
              },
            );
          } catch (error) {
            if (error instanceof ConflictException) throw error;
            throw new ServiceUnavailableException(
              '无法核对 ' + t.name + ' 的 Docker 状态，请检查连接和权限',
            );
          }
        }),
      );
      items.push(...groups.flat());
    }
    const review = digest(
      targets.map((t) => [
        imageEndpoint(t),
        engineIds[t.id],
        items
          .filter((i) => i.serverId === t.id)
          .map((i) => [i.imageId, i.reference, i.identity, i.reasons.slice().sort()]),
      ]),
    );
    return {
      engineIds,
      items,
      review,
      canDelete: items.length > 0 && items.every((i) => !i.reasons.length),
    };
  }
}
