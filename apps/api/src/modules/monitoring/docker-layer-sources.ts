import { DockerResources } from '../../infrastructure/docker/resources';
import type { DockerEngine } from '../../infrastructure/docker/engine';

export async function dockerLayerSources(engine: DockerEngine) {
  const { DockerRootDir, Driver } = await new DockerResources(engine).info();
  const images = await new DockerResources(engine).images<
    Array<{ Id: string; Size: number; RepoTags?: string[] }>
  >();
  const records = images.slice(0, 65).map(({ Id, Size, RepoTags }) => ({
    Id,
    Size,
    RepoTags: RepoTags?.slice(0, 12).map((t) => t.slice(0, 256)),
  }));
  const details: Record<string, unknown> = {};
  let bytes = 0;
  if (Driver === 'overlay2') {
    for (let i = 0; i < Math.min(records.length, 64) && bytes < 512 * 1024; i += 4) {
      await Promise.all(
        records.slice(i, Math.min(i + 4, 64)).map(async ({ Id }) => {
          if (!/^sha256:[a-f0-9]{64}$/.test(Id)) return;
          try {
            const info = await new DockerResources(engine).image<{
              Id: string;
              GraphDriver?: { Name: string; Data?: { UpperDir?: string; LowerDir?: string } };
            }>(Id);
            const driver = info.GraphDriver;
            const detail = {
              Id: info.Id,
              GraphDriver: {
                Name: driver?.Name,
                Data: { UpperDir: driver?.Data?.UpperDir, LowerDir: driver?.Data?.LowerDir },
              },
            };
            const size = Buffer.byteLength(JSON.stringify(detail));
            if (bytes + size <= 512 * 1024) {
              details[Id] = detail;
              bytes += size;
            }
          } catch {
            /* The host scan marks missing details as partial. */
          }
        }),
      );
    }
  }
  return { info: { DockerRootDir, Driver }, records, details };
}
