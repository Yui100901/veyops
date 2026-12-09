import { DockerEngine } from './engine';
import { DockerResources } from './resources';
import { imageId } from './app-transfer/types';
export async function layerEvidence(e: DockerEngine, focus?: string, containerIds: string[] = []) {
  const api = new DockerResources(e),
    id = (await api.info()).ID;
  const all = await api.images<{ Id: string; RepoTags?: string[]; Size?: number }[]>(),
    budget = 24;
  const wanted = all
    .slice()
    .sort((a, b) => Number(b.Id === focus) - Number(a.Id === focus))
    .slice(0, budget);
  type Usage = {
    Images?: { Id: string; SharedSize: number }[];
    Volumes?: { Name: string; UsageData?: { Size: number } }[];
  };
  const usages: Usage = await e.json<Usage>('/system/df?type=image&type=volume').catch(() => ({}));
  const volumes = (usages.Volumes ?? []).slice(0, 500).map((v) => ({
    name: v.Name,
    bytes:
      typeof v.UsageData?.Size === 'number' &&
      Number.isSafeInteger(v.UsageData.Size) &&
      v.UsageData.Size >= 0
        ? v.UsageData.Size
        : null,
  }));

  const layers: {
    id: string;
    tags: string[];
    bytes: number | null;
    sharedBytes: number | null;
    layers: string[] | null;
  }[] = [];
  for (let i = 0; i < wanted.length; i += 4) {
    const records = await Promise.all(
      wanted.slice(i, i + 4).map(async (v) => {
        let ids: string[] | null = null;
        try {
          const image = await api.image<{ Id: string; RootFS?: { Layers: string[] } }>(v.Id);
          const list = image.RootFS?.Layers;
          if (image.Id === v.Id && list && list.length <= 256 && list.every((v) => imageId.test(v)))
            ids = list;
        } catch {
          /* Keep unavailable details unknown. */
        }
        const shared = usages.Images?.find((u) => u.Id === v.Id)?.SharedSize;
        return {
          id: v.Id,
          tags: (v.RepoTags ?? []).slice(0, 20),
          bytes: typeof v.Size === 'number' && v.Size >= 0 ? v.Size : null,
          sharedBytes: typeof shared === 'number' && shared >= 0 ? shared : null,
          layers: ids,
        };
      }),
    );
    layers.push(...records);
  }
  const refs = new Map<string, string[]>();
  for (const i of layers)
    for (const layer of i.layers ?? []) refs.set(layer, [...(refs.get(layer) ?? []), i.id]);
  const restarts: Record<string, number | null> = {};
  for (let i = 0; i < Math.min(containerIds.length, 16); i += 4)
    await Promise.all(
      containerIds.slice(i, i + 4).map(async (c) => {
        try {
          const v = await api.container(c);
          restarts[c] = v.Id === c && Number.isSafeInteger(v.RestartCount) ? v.RestartCount : null;
        } catch {
          restarts[c] = null;
        }
      }),
    );
  if (!id || (await api.info()).ID !== id) throw Error('引擎身份变化');
  return {
    engine: id,
    observedAt: Date.now(),
    images: layers,
    volumes,
    sharedLayers: [...refs]
      .filter(([, ids]) => ids.length > 1)
      .map(([layer, images]) => ({ layer, images })),
    complete: all.length <= budget && layers.every((l) => l.layers !== null),
    restarts,
  };
}
