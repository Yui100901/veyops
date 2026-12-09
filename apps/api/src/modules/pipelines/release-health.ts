import type { DockerEngine } from '../../infrastructure/docker/engine';
import { containerPath, type ContainerInspect } from '../../infrastructure/docker/containers';
import { replicaLimit } from '../deployments/compose-version-evidence';
import { setTimeout as delay } from 'node:timers/promises';
import { SshExecutionError } from '../../infrastructure/ssh/ssh.service';
import { BuildCommandError } from '../builds/builds.service';
import { shellQuote as quote } from './pipeline.validation';

export function httpHealthCheck(url: string, timeoutSeconds: number) {
  return `set -eu
status=$(curl --disable --fail --silent --show-error --output /dev/null --write-out '%{http_code}' --max-time ${timeoutSeconds} --proto '=http,https' -- ${quote(url)})
case "$status" in 2[0-9][0-9]) ;; *) echo "非成功 HTTP 状态：$status" >&2; exit 1 ;; esac`;
}

export async function composeHealthCheck(
  engine: DockerEngine,
  project: string,
  services: string[],
  expectedEngine?: string,
) {
  if (expectedEngine && (await engine.json<{ ID: string }>('/info')).ID !== expectedEngine)
    throw Error('发布目标 Docker 引擎已变化');
  const url =
    '/containers/json?' +
    new URLSearchParams({
      all: '1',
      limit: String(replicaLimit + 1),
      filters: JSON.stringify({ label: ['com.docker.compose.project=' + project] }),
    });
  const members = async () => {
    const rows = await engine.json<{ Id: string }[]>(url);
    if (rows.length > replicaLimit) throw Error('Compose 实例超过采样上限');
    return rows.map((r) => containerPath(r.Id)).sort();
  };
  const initial = await members();
  let running = false;
  for (const path of initial) {
    const c = await engine.json<ContainerInspect>(path + '/json');
    const labels = c.Config.Labels;
    if (containerPath(c.Id) !== path || labels?.['com.docker.compose.project'] !== project)
      throw Error('Compose 容器身份已变化');
    if (
      !services.includes(labels['com.docker.compose.service'] ?? '') ||
      labels['com.docker.compose.oneoff']?.toLowerCase() === 'true'
    )
      continue;
    const state = c.State;
    if (
      state.Status === 'running' &&
      state.ExitCode === 0 &&
      (!state.Health || state.Health.Status === 'healthy')
    )
      running = true;
    else if (!(state.Status === 'exited' && state.ExitCode === 0 && !state.Health))
      throw new BuildCommandError(1, 'Compose 容器尚未就绪或健康检查失败');
  }
  if (!running) throw new BuildCommandError(1, '没有找到运行中的 Compose 服务容器');
  if (JSON.stringify(await members()) !== JSON.stringify(initial))
    throw new BuildCommandError(1, '健康检查期间实例发生变化');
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
