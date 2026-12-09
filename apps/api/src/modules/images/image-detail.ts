import { DockerResources } from '../../infrastructure/docker/resources';
import { ConflictException } from '@nestjs/common';
import { DockerEngine } from '../../infrastructure/docker/engine';
import { inspectedPlatform, inspectImage } from '../../infrastructure/docker/images';

interface Layer {
  Id: string;
  Created: number;
  Size?: number;
}
interface ImageUser {
  Id: string;
  Names: string[];
  State: string;
  ImageID: string;
}
export async function imageDetail(engine: DockerEngine, id: string) {
  const inspected = await inspectImage(engine, id);
  if (!inspected || inspected.Id !== id)
    throw new ConflictException('镜像已删除或身份已变化，请刷新清单');
  const filters = new URLSearchParams({ all: '1', filters: JSON.stringify({ ancestor: [id] }) });
  const [layers, containers] = await Promise.all([
    new DockerResources(engine).history<Layer[]>(id),
    new DockerResources(engine).containers<ImageUser[]>(filters),
  ]);
  return {
    platform: inspectedPlatform(inspected),
    observedAt: Date.now(),
    containers: containers
      .filter((c) => c.ImageID === id)
      .map((c) => ({ id: c.Id, name: c.Names[0]?.replace(/^\//, '') ?? c.Id, state: c.State })),
    history: layers.map((row) => ({
      id: /^sha256:[0-9a-f]{64}$/.test(row.Id) ? row.Id : null,
      size: Number.isSafeInteger(row.Size) && row.Size! >= 0 ? row.Size : null,
      created: row.Created > 0 ? row.Created : null,
    })),
  };
}
