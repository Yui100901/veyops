import { DockerResources } from '../../infrastructure/docker/resources';
import type { DockerEngine } from '../../infrastructure/docker/engine';
import { listContainers, labels } from '../../infrastructure/docker/containers';
import { parseMountInventory } from './mount-inventory-data';

export async function collectMounts(engine: DockerEngine) {
  const { ID } = await new DockerResources(engine).info();
  const notes = new Set<string>();
  const items = await listContainers(engine).catch(() => {
    notes.add('CONTAINER_LIST');
    return [];
  });
  type Volume = { Name: string; Scope: string; Driver: string; Mountpoint: string };
  const response = await new DockerResources(engine)
    .volumes<{ Volumes: Volume[] | null; Warnings?: string[] }>()
    .catch(() => {
      notes.add('VOLUME_LIST');
      return { Volumes: [], Warnings: [] };
    });
  const all = response.Volumes ?? [];
  if (response.Warnings?.length) notes.add('VOLUME_LIST');
  if (items.length > 256) notes.add('CONTAINER_LIMIT');
  if (all.length > 256) notes.add('VOLUME_LIMIT');
  let remaining = 2048;
  const containers = items.slice(0, 256).map((row) => {
    const entries = row.Mounts;
    if (!Array.isArray(entries)) notes.add('CONTAINER_INSPECT');
    if (entries && entries.length > remaining) notes.add('MOUNT_LIMIT');
    const mounts =
      entries?.slice(0, remaining).map((m) => ({
        type: m.Type,
        name: m.Name ?? null,
        source: m.Source || null,
        target: m.Destination,
        rw: m.RW ?? null,
      })) ?? null;
    remaining -= mounts?.length ?? 0;
    return {
      id: row.Id,
      name: row.Names[0]?.replace(/^\//, ''),
      state: row.State,
      ...labels(row.Labels),
      hints: null,
      mounts,
    };
  });
  const volumes = all
    .slice(0, 256)
    .map((v) => ({ name: v.Name, driver: v.Driver, scope: v.Scope, mountpoint: v.Mountpoint }));
  let raw = JSON.stringify({ engine: ID, containers, volumes, notes: [...notes] });
  while (Buffer.byteLength(raw) > 768 * 1024 && (containers.length || volumes.length)) {
    if (containers.length) containers.pop();
    else volumes.pop();
    notes.add('OUTPUT_LIMIT');
    raw = JSON.stringify({ engine: ID, containers, volumes, notes: [...notes] });
  }
  return parseMountInventory(raw);
}
