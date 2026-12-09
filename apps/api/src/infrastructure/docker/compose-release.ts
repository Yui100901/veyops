import { createHash, randomUUID } from 'node:crypto';
import { Readable } from 'node:stream';
import { setTimeout as delay } from 'node:timers/promises';
import { DockerEngine, EngineError, readBytes } from './engine';
import { DockerResources } from './resources';
import { inspectImage } from './images';
import type { ContainerInspect } from './containers';
import type { ComposePlan, ComposeResource, ComposeService } from './compose-plan';

const managed = 'io.veyops.compose.managed',
  hashLabel = 'io.veyops.compose.config-hash',
  operation = 'io.veyops.compose.operation';
type Instance = ContainerInspect & {
  HostConfig?: { Mounts?: { Target: string }[] };
  Config: ContainerInspect['Config'] & { Volumes?: Record<string, unknown> };
  Mounts?: { Type: string; Name?: string; Destination: string; RW: boolean }[];
};
type Switch = {
  service: ComposeService;
  name: string;
  old: Instance | null;
  id?: string;
  next: string;
  backup: string;
  touched?: boolean;
  reused?: boolean;
  changed?: boolean;
};
export class ComposeRecoveryError extends Error {}
export type EngineConnection = <T>(
  run: (engine: DockerEngine) => Promise<T>,
  recovery?: boolean,
) => Promise<T>;
function ownerLabels(project: string, kind: string, key: string) {
  return {
    'com.docker.compose.project': project,
    ['com.docker.compose.' + kind]: key,
    [managed]: '1',
  };
}
async function checkResource(
  engine: DockerEngine,
  kind: 'volume' | 'network',
  resource: ComposeResource,
  project: string,
) {
  const api = new DockerResources(engine);
  const labels = ownerLabels(project, kind, resource.key);
  try {
    const current = await api[kind]<{
      Name: string;
      Labels?: Record<string, string>;
      Driver?: string;
    }>(resource.name);
    if (
      current.Name !== resource.name ||
      (!resource.external && Object.entries(labels).some(([k, v]) => current.Labels?.[k] !== v)) ||
      (resource.driver && current.Driver !== resource.driver)
    )
      throw Error('Compose ' + kind + ' 名称冲突或配置已变化：' + resource.name);
    return true;
  } catch (error) {
    if (!(error instanceof EngineError && error.status === 404)) throw error;
    if (resource.external) throw Error('外部 ' + kind + ' 不存在：' + resource.name);
    return false;
  }
}
async function ensureResources(engine: DockerEngine, plan: ComposePlan) {
  const missing: { kind: 'volume' | 'network'; resource: ComposeResource }[] = [];
  for (const [kind, resources] of [
    ['volume', plan.volumes],
    ['network', plan.networks],
  ] as const)
    for (const resource of resources)
      if (!(await checkResource(engine, kind, resource, plan.project)))
        missing.push({ kind, resource });
  for (const { kind, resource } of missing) {
    const payload = {
      Name: resource.name,
      Driver: resource.driver,
      Labels: ownerLabels(plan.project, kind, resource.key),
      ...(kind === 'network' && { CheckDuplicate: true }),
    };
    await readBytes(
      await engine.stream(
        '/' + kind + 's/create',
        'POST',
        Readable.from([JSON.stringify(payload)]),
        { 'Content-Type': 'application/json' },
      ),
    );
    await checkResource(engine, kind, resource, plan.project);
  }
}
async function waitState(api: DockerResources, id: string, condition: string, signal: AbortSignal) {
  const end = Date.now() + 90000;
  do {
    signal.throwIfAborted();
    const { State: s } = await api.container(id);
    if (
      condition === 'service_started' &&
      (s.Status === 'running' || (s.Status === 'exited' && s.ExitCode === 0))
    )
      return;
    if (condition === 'service_healthy' && s.Health?.Status === 'healthy' && s.Status === 'running')
      return;
    if (condition === 'service_completed_successfully' && s.Status === 'exited' && s.ExitCode === 0)
      return;
    if (
      s.Health?.Status === 'unhealthy' ||
      ['exited', 'dead', 'removing'].includes(s.Status) ||
      (condition === 'service_healthy' && !s.Health)
    )
      throw Error('服务未满足 ' + condition);
    await delay(400, undefined, { signal });
  } while (Date.now() < end);
  throw Error('等待 ' + condition + ' 超时');
}
/** Prepare against immutable image IDs. The pipeline owns the per-target deployment lease. */
export async function pinComposeImages(
  engine: DockerEngine,
  plan: ComposePlan,
  expected: Record<string, string | undefined>,
) {
  const pins: Record<string, string> = Object.create(null);
  for (const ref of new Set(plan.services.map((s) => s.image))) {
    const image = await inspectImage(engine, ref);
    if (
      !image?.Id ||
      !/^sha256:[0-9a-f]{64}$/.test(image.Id) ||
      (expected[ref] && image.Id !== expected[ref])
    )
      throw Error('发布镜像身份不匹配：' + ref);
    pins[ref] = image.Id;
  }
  return pins;
}
export async function applyCompose(
  plan: ComposePlan,
  pins: Record<string, string>,
  engineId: string,
  connect: EngineConnection,
  log: (message: string) => void,
) {
  const steps: Switch[] = [];
  let operationStage: string | undefined;
  const token = randomUUID();
  const running = (c: Instance) => c.State.Status === 'running';
  const assertEngine = async (api: DockerResources) => {
    if ((await api.info()).ID !== engineId) throw Error('发布目标 Docker 引擎已变化');
  };
  try {
    await connect(async (engine) => {
      const api = new DockerResources(engine);
      await assertEngine(api);
      await pinComposeImages(engine, plan, pins);
      const filter = new URLSearchParams({
        all: '1',
        filters: JSON.stringify({ label: ['com.docker.compose.project=' + plan.project] }),
      });
      const existing = await api.containers<{ Id: string }[]>(filter);
      for (const { Id } of existing) {
        const c = await api.container(Id);
        const name = c.Config.Labels?.['com.docker.compose.service'];
        if (
          !name ||
          c.Config.Labels?.[managed] !== '1' ||
          c.Name !== '/' + plan.project + '-' + name + '-1' ||
          !plan.services.some((s) => s.name === name)
        )
          throw Error('发布项目含外部实例、待核查的恢复副本或已移除的服务：' + c.Name);
      }
      for (const [i, service] of plan.services.entries()) {
        const endpoints = (service.spec.NetworkingConfig as { EndpointsConfig: object })
          .EndpointsConfig;
        if (engine.apiMinorVersion < 44 && Object.keys(endpoints).length > 1)
          throw Error('services.' + service.name + '.networks 多网络需要 Engine API 1.44 或以上');
        const name = plan.project + '-' + service.name + '-1';
        const old = await api.byName<Instance>(name);
        if (
          old &&
          (old.Config.Labels?.[managed] !== '1' ||
            old.Config.Labels?.['com.docker.compose.project'] !== plan.project ||
            old.Config.Labels?.['com.docker.compose.service'] !== service.name)
        )
          throw Error('服务容器名称已被占用：' + name);
        steps.push({
          name,
          service,
          old,
          next: 'veyops-candidate-' + token + '-' + i,
          backup: 'veyops-retained-' + token + '-' + i,
        });
      }
      await ensureResources(engine, plan);
      for (const step of steps) {
        const { service, old } = step;
        operationStage = service.name + ' 准备候选容器';
        const signature = createHash('sha256')
          .update(JSON.stringify([service.image, service.spec, pins[service.image]]))
          .digest('hex');
        if (old?.Config.Labels?.[hashLabel] === signature && old.Image === pins[service.image]) {
          step.id = old.Id;
          step.reused = true;
          continue;
        }
        const host = service.spec.HostConfig as {
          Mounts: { Target: string; Type: string; Source?: string }[];
        };
        const mounts = host.Mounts.map((mount) => {
          if (mount.Type !== 'volume' || mount.Source) return mount;
          const retained = old?.Mounts?.find(
            (m) => m.Type === 'volume' && m.Name && m.Destination === mount.Target,
          );
          return retained
            ? { ...mount, Source: retained.Name, VolumeOptions: { NoCopy: true } }
            : mount;
        });
        const preserve = (old?.Mounts ?? [])
          .filter(
            (m) =>
              m.Type === 'volume' &&
              m.Name &&
              Object.hasOwn(old?.Config.Volumes ?? {}, m.Destination) &&
              !old?.HostConfig?.Mounts?.some((v) => v.Target === m.Destination) &&
              !host.Mounts.some((v) => v.Target === m.Destination),
          )
          .map((m) => ({
            Type: 'volume',
            Source: m.Name,
            Target: m.Destination,
            ReadOnly: !m.RW,
            VolumeOptions: { NoCopy: true },
          }));
        step.changed = true;
        step.id = await api.create(step.next, {
          ...service.spec,
          Image: service.image,
          HostConfig: { ...host, Mounts: [...mounts, ...preserve] },
          Labels: {
            ...(service.spec.Labels as Record<string, string>),
            [operation]: token,
            [hashLabel]: signature,
          },
        });
        if ((await api.container(step.id)).Image !== pins[service.image])
          throw Error('创建期间镜像标签变化：' + service.name);
      }
      const byService = new Map(steps.map((step) => [step.service.name, step]));
      for (const step of steps) {
        const { old, service, id } = step;
        operationStage = service.name + ' 切换及健康核验';
        for (const [dep, condition] of Object.entries(service.depends))
          await waitState(api, byService.get(dep)!.id!, condition, engine.signal);
        if (step.reused) {
          if (old && !running(old)) {
            step.touched = true;
            await api.control(id!, 'START');
          }
        } else {
          if (old) {
            if ((await api.byName<Instance>(step.name))?.Id !== old.Id)
              throw Error('服务容器身份已变化：' + service.name);
            step.touched = true;
            if (running(old)) await api.control(old.Id, 'STOP');
            await api.rename(old.Id, step.backup);
          }
          await api.rename(id!, step.name);
          await api.control(id!, 'START');
        }
        const current = await api.container(id!);
        await waitState(
          api,
          id!,
          current.State.Health ? 'service_healthy' : 'service_started',
          engine.signal,
        );
        log(service.name + ' 已就绪\n');
      }
    });
  } catch (error) {
    if (operationStage) log(operationStage + ' 失败\n');
    const failures: string[] = [];
    if (!steps.some((s) => s.changed || s.touched)) throw error;
    try {
      await connect(async (engine) => {
        const api = new DockerResources(engine);
        await assertEngine(api);
        for (const step of [...steps].reverse()) {
          try {
            if (step.changed) {
              const candidate = step.id
                ? await api.container<Instance>(step.id)
                : await api.byName<Instance>(step.next);
              if (candidate) {
                if (candidate.Config.Labels?.[operation] !== token)
                  throw Error('候选容器身份不匹配');
                if (running(candidate)) await api.control(candidate.Id, 'STOP');
                await api.removeStopped(candidate.Id);
              }
            }
            if (step.old && step.touched) {
              const old = await api.container<Instance>(step.old.Id);
              if (old.Name === '/' + step.backup) await api.rename(old.Id, step.name);
              else if (old.Name !== '/' + step.name) throw Error('旧实例名称变化');
            }
          } catch {
            failures.push(step.name);
          }
        }
        // Reclaim names in reverse order, then bring dependencies back before their consumers.
        for (const step of steps) {
          if (failures.includes(step.name) || !(step.changed || step.touched)) continue;
          try {
            if (step.touched && step.old) {
              const old = await api.container<Instance>(step.old.Id);
              if (old.Name !== '/' + step.name) throw Error('旧实例名称变化');
              if (running(step.old) && !running(old)) await api.control(old.Id, 'START');
              if (!running(step.old) && running(old)) await api.control(old.Id, 'STOP');
              if (step.old.State.Health?.Status === 'healthy' && running(step.old))
                await waitState(api, old.Id, 'service_healthy', engine.signal);
              const restored = await api.container<Instance>(old.Id);
              if (
                restored.Name !== '/' + step.name ||
                restored.Image !== step.old.Image ||
                running(restored) !== running(step.old)
              )
                throw Error('旧实例恢复核验失败');
            }
            log(step.service.name + ' 已撤销本次切换\n');
          } catch {
            failures.push(step.name);
          }
        }
      }, true);
    } catch {
      failures.push('无法连接原引擎');
    }
    if (failures.length)
      throw new ComposeRecoveryError('Compose 激活失败，恢复未完成：' + failures.join('、'), {
        cause: error,
      });
    throw error;
  }
  const retained = steps.filter((step) => step.old && !step.reused);
  if (!retained.length) return;
  const pending: string[] = [];
  try {
    await connect(async (engine) => {
      const api = new DockerResources(engine);
      await assertEngine(api);
      for (const step of retained) {
        try {
          const old = await api.container(step.old!.Id);
          if (old.Name !== '/' + step.backup) throw Error('旧实例名称变化');
          await api.removeStopped(old.Id);
        } catch {
          pending.push(step.name);
        }
      }
    }, true);
  } catch {
    pending.push('无法连接原引擎');
  }
  if (pending.length)
    throw new ComposeRecoveryError('发布已切换，旧实例清理待核查：' + pending.join('、'));
}
