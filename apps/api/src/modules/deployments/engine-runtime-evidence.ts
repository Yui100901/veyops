import type { SshService, SshTarget } from '../../infrastructure/ssh/ssh.service';
import { releaseWorker } from '../pipelines/go-release-worker';
import { DockerResources } from '../../infrastructure/docker/resources';
import { containerPath } from '../../infrastructure/docker/containers';
import { inspectImage } from '../../infrastructure/docker/images';
import type { DockerEngine } from '../../infrastructure/docker/engine';
import {
  dockerImageId,
  dockerName,
  dockerPlatform,
  replicaLimit,
  type ComposeRuntime,
} from './compose-version-evidence';

export async function engineRuntimeEvidence(
  engine: DockerEngine,
  project: string,
  standalone: boolean,
  expected: string[],
) {
  const filters = standalone
    ? { name: ['^/' + project.replace(/\./g, '\\.') + '$'] }
    : { label: ['com.docker.compose.project=' + project] };
  const url = new URLSearchParams({
    filters: JSON.stringify({ status: ['running'], ...filters }),
    limit: String(replicaLimit + 1),
  });
  const members = async () => {
    const rows = await new DockerResources(engine).containers<{ Id: string }[]>(url);
    if (rows.length > replicaLimit) throw Error('实例超出上限');
    return rows
      .map((r) => {
        containerPath(r.Id);
        return r.Id;
      })
      .sort();
  };
  const initial = await members(),
    runtime: ComposeRuntime = { replicas: [], platforms: new Map() };
  const names = new Set<string>();
  const required = new Set(expected);
  for (let start = 0; start < initial.length; start += 4) {
    const batch = await Promise.all(
      initial.slice(start, start + 4).map(async (id) => {
        const c = await new DockerResources(engine).container<{
          Id: string;
          Name: string;
          Image: string;
          Config: { Image: string; Labels?: Record<string, string> };
          State: { Running: boolean };
        }>(id);
        const labels = c.Config.Labels,
          name = c.Name.replace(/^\//, '');
        if (!standalone && labels?.['com.docker.compose.oneoff']?.toLowerCase() === 'true') return;
        if (
          c.Id !== id ||
          !dockerName.test(name) ||
          (!standalone && labels?.['com.docker.compose.oneoff']?.toLowerCase() !== 'false') ||
          !c.State.Running ||
          !dockerImageId.test(c.Image) ||
          !/^[a-zA-Z0-9._:@/-]{1,512}$/.test(c.Config.Image)
        )
          throw Error('运行实例身份已变化');
        if (standalone ? name !== project : labels?.['com.docker.compose.project'] !== project)
          throw Error('实例不属于当前发布');
        const service = standalone ? name : labels?.['com.docker.compose.service'];
        if (!service || !dockerName.test(service)) throw Error('缺少服务标识');
        return { name, service, imageId: c.Image, reference: c.Config.Image };
      }),
    );
    for (const r of batch)
      if (r) {
        if (names.has(r.name)) throw Error('运行实例名称重复');
        names.add(r.name);
        runtime.replicas.push(r);
        required.add(r.imageId);
      }
  }
  for (const id of required) {
    if (!dockerImageId.test(id)) throw Error('无效镜像 ID');
    const image = await inspectImage(engine, id);
    if (image?.Id === id && image.Os && image.Architecture) {
      const platform = [image.Os, image.Architecture, image.Variant].filter(Boolean).join('/');
      if (!dockerPlatform.test(platform)) throw Error('无效镜像平台');
      runtime.platforms.set(id, platform);
    }
  }
  if (JSON.stringify(await members()) !== JSON.stringify(initial))
    throw Error('采样期间容器发生变化');
  return runtime;
}

export async function targetRuntimeEvidence(
  ssh: Partial<Pick<SshService, 'withReleaseTarget' | 'withDocker'>>,
  target: SshTarget,
  timeout: number,
  signal: AbortSignal | undefined,
  project: string,
  standalone: boolean,
  expected: string[],
  engineId?: string,
): Promise<ComposeRuntime | undefined> {
  if (process.env.VEYOPS_RELEASE_GO_BINARY) {
    if (!ssh.withReleaseTarget || !engineId) return;
    const result = await ssh.withReleaseTarget(target, { timeout, signal }, (access, deadline) =>
      releaseWorker<{ replicas: ComposeRuntime['replicas']; platforms: Record<string, string> }>(
        'runtime-version',
        { ...access, runtime: { project, standalone, expected, engineId } },
        deadline,
      ),
    );
    return { replicas: result.replicas, platforms: new Map(Object.entries(result.platforms)) };
  }
  return ssh.withDocker?.(target, { timeout, signal }, async (engine) => {
    if (engineId && (await new DockerResources(engine).info()).ID !== engineId) return;
    return engineRuntimeEvidence(engine, project, standalone, expected);
  });
}