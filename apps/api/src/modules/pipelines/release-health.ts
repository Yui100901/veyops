import { DockerResources } from '../../infrastructure/docker/resources';
import type { DockerEngine } from '../../infrastructure/docker/engine';
import { type ContainerInspect } from '../../infrastructure/docker/containers';
import { inspectImage } from '../../infrastructure/docker/images';
import { dockerImageId, replicaLimit } from '../deployments/compose-version-evidence';
import { setTimeout as delay } from 'node:timers/promises';
import { SshExecutionError } from '../../infrastructure/ssh/ssh.service';
import { BuildCommandError } from '../builds/builds.service';
import { shellQuote as quote } from './pipeline.validation';

export function httpHealthCheck(url: string, timeoutSeconds: number) {
  return `set -eu
status=$(curl --disable --fail --silent --show-error --output /dev/null --write-out '%{http_code}' --max-time ${timeoutSeconds} --proto '=http,https' -- ${quote(url)})
case "$status" in 2[0-9][0-9]) ;; *) echo "非成功 HTTP 状态：$status" >&2; exit 1 ;; esac`;
}

async function visitComposeMembers(
  engine: DockerEngine,
  project: string,
  services: string[],
  expectedEngine: string | undefined,
  visit: (container: ContainerInspect) => void,
) {
  if (expectedEngine && (await new DockerResources(engine).info()).ID !== expectedEngine)
    throw Error('发布目标 Docker 引擎已变化');
  const url = new URLSearchParams({
    all: '1',
    limit: String(replicaLimit + 1),
    filters: JSON.stringify({ label: ['com.docker.compose.project=' + project] }),
  });
  const members = async () => {
    const rows = await new DockerResources(engine).containers<{ Id: string }[]>(url);
    if (rows.length > replicaLimit) throw Error('Compose 实例超过采样上限');
    return rows.map((r) => r.Id).sort();
  };
  const initial = await members();
  for (const id of initial) {
    const c = await new DockerResources(engine).container<ContainerInspect>(id);
    const labels = c.Config.Labels;
    if (c.Id !== id || labels?.['com.docker.compose.project'] !== project)
      throw Error('Compose 容器身份已变化');
    if (
      !services.includes(labels['com.docker.compose.service'] ?? '') ||
      labels['com.docker.compose.oneoff']?.toLowerCase() === 'true'
    )
      continue;
    visit(c);
  }
  if (JSON.stringify(await members()) !== JSON.stringify(initial))
    throw new BuildCommandError(1, '核验期间 Compose 实例发生变化');
}

export async function verifyComposeImages(
  engine: DockerEngine,
  project: string,
  services: string[],
  pins: { imageReference: string; imageId?: string }[],
  expectedEngine?: string,
) {
  const expected = new Map<string, string>();
  for (const pin of pins) {
    const id = (await inspectImage(engine, pin.imageReference))?.Id;
    if (!id || !dockerImageId.test(id) || (pin.imageId && pin.imageId !== id))
      throw new BuildCommandError(1, 'Compose 发布镜像的引用已变化');
    expected.set(pin.imageReference, id);
  }
  const matched = new Set<string>();
  await visitComposeMembers(engine, project, services, expectedEngine, (c) => {
    const reference = c.Config.Image;
    const id = expected.get(reference);
    if (!id) return;
    if (
      id !== c.Image ||
      !(c.State.Status === 'running' || (c.State.Status === 'exited' && c.State.ExitCode === 0))
    )
      throw new BuildCommandError(1, 'Compose 容器未成功启动或实际镜像与发布产物不一致');
    matched.add(reference);
  });
  if (!expected.size || matched.size !== expected.size)
    throw new BuildCommandError(1, 'Compose 没有启动使用本次发布产物的容器');
  return expected;
}

export async function composeHealthCheck(
  engine: DockerEngine,
  project: string,
  services: string[],
  expectedEngine?: string,
) {
  let running = false;
  await visitComposeMembers(engine, project, services, expectedEngine, (c) => {
    const state = c.State;
    if (
      state.Status === 'running' &&
      state.ExitCode === 0 &&
      (!state.Health || state.Health.Status === 'healthy')
    )
      running = true;
    else if (!(state.Status === 'exited' && state.ExitCode === 0 && !state.Health))
      throw new BuildCommandError(1, 'Compose 容器尚未就绪或健康检查失败');
  });
  if (!running) throw new BuildCommandError(1, '没有找到运行中的 Compose 服务容器');
}

export async function waitForReleaseHealth(
  checks: (() => Promise<unknown>)[],
  policy: { attempts: number; intervalSeconds: number } | undefined,
  signal: AbortSignal,
  log: (message: string) => void,
) {
  const attempts = policy?.attempts ?? 1;
  for (let attempt = 1; attempt <= attempts; attempt++) {
    if (signal.aborted) throw new SshExecutionError('健康检查已取消', 'CANCELLED');
    try {
      for (const check of checks) await check();
      return;
    } catch (error) {
      if (!(error instanceof BuildCommandError) || attempt === attempts) throw error;
      log(`健康检查第 ${attempt}/${attempts} 次未通过，等待下一次检查\n`);
      await delay((policy?.intervalSeconds ?? 0) * 1000, undefined, { signal }).catch((error) => {
        if (signal.aborted) throw new SshExecutionError('健康检查已取消', 'CANCELLED');
        throw error;
      });
    }
  }
}
