import { setTimeout as sleep } from 'node:timers/promises';
import { EngineError } from './engine';
import { DockerResources } from './resources';
import {
  prepareRecreation,
  recreationOwner,
  RecreationError,
  type RecreationSummary,
  type RecreationInspect,
} from './recreation-plan';

type Progress = { step: string; candidateId?: string; cutover?: boolean };
export interface RecreationReceipt {
  id: string;
  summary: RecreationSummary;
  fingerprint: string;
  candidateId: string | null;
  cutover: boolean;
  step?: string;
  updatedAt?: number;
}
export const previousName = (id: string) => 'veyops-previous-' + id;
export const candidateName = (id: string) => 'veyops-next-' + id;
function requireState(ok: unknown, msg: string): asserts ok {
  if (!ok) throw new RecreationError(msg);
}
function owns(c: RecreationInspect, r: RecreationReceipt) {
  return (
    c.Config.Labels?.[recreationOwner] === r.id &&
    c.Id !== r.summary.originalId &&
    c.Image === r.summary.targetImage &&
    (!r.candidateId || c.Id === r.candidateId)
  );
}
export async function replaceContainer(
  api: DockerResources,
  r: RecreationReceipt,
  save: (p: Progress) => Promise<void>,
  signal: AbortSignal,
  wait = (ms: number) => sleep(ms, undefined, { signal }),
  healthBudget = 60000,
) {
  const s = r.summary;
  const prepare = async () => {
    const plan = await prepareRecreation(api, s.originalId, s.reference);
    requireState(
      plan.fingerprint === r.fingerprint,
      '预览已过期，原容器、卷、网络、镜像或状态已变化',
    );
    return plan.body;
  };
  const body = await prepare();
  const next = candidateName(r.id),
    backup = previousName(r.id);
  requireState(
    !(await api.byName(next)) && !(await api.byName(backup)),
    '本次操作使用的临时名称已被占用',
  );
  await save({ step: 'CREATING' });
  let id: string;
  try {
    id = await api.create(next, { ...body, Labels: { ...body.Labels, [recreationOwner]: r.id } });
  } catch (error) {
    if (error instanceof EngineError && [400, 404, 409].includes(error.status))
      await save({ step: 'REJECTED' });
    throw error;
  }
  await save({ step: 'CANDIDATE', candidateId: id });
  await prepare();
  await save({ step: s.wasRunning ? 'STOPPING' : 'CUTOVER', cutover: true });
  if (s.wasRunning) {
    await api.control(s.originalId, 'STOP');
    await save({ step: 'CUTOVER' });
  }
  const stopped = await api.container<RecreationInspect>(s.originalId);
  requireState(
    stopped.Id === s.originalId && stopped.Name === '/' + s.name && !stopped.State.Running,
    '原实例未停止或名称已变化',
  );
  if (s.restartPolicy.Name !== 'no')
    await api.restartPolicy(s.originalId, { Name: 'no', MaximumRetryCount: 0 });
  await save({ step: 'RENAMING_ORIGINAL' });
  await api.rename(s.originalId, backup);
  await api.rename(id, s.name);
  if (s.wasRunning) {
    await save({ step: 'STARTING' });
    await api.control(id, 'START');
  }
  await save({ step: 'VERIFYING' });
  const retained = await api.container<RecreationInspect>(s.originalId);
  requireState(
    retained.Name === '/' + backup &&
      !retained.State.Running &&
      (await api.info()).ID === s.engineId,
    '旧实例或引擎身份变化',
  );
  const deadline = Date.now() + healthBudget;
  let runningSamples = 0;
  do {
    signal.throwIfAborted();
    const c = await api.container<RecreationInspect>(id);
    requireState(c.Id === id && owns(c, r) && c.Name === '/' + s.name, '候选身份或名称已变化');
    if (!s.wasRunning) {
      requireState(['created', 'exited'].includes(c.State.Status), '候选意外启动');
      return 'STOPPED';
    }
    requireState(c.State.Status === 'running' && !c.RestartCount, '候选未稳定运行');
    const health = c.State.Health?.Status;
    if (health === 'healthy') return 'HEALTHY';
    requireState(health !== 'unhealthy', '候选健康检查失败');
    if (
      !health &&
      (!c.Config.Healthcheck?.Test?.length || c.Config.Healthcheck.Test[0] === 'NONE') &&
      ++runningSamples >= 3
    )
      return 'RUNNING';
    if (Date.now() >= deadline) break;
    await wait(1000);
  } while (true);
  throw new RecreationError('候选健康检查超时');
}
export async function recoverContainer(
  api: DockerResources,
  r: RecreationReceipt,
  discovered?: (id: string) => Promise<void>,
) {
  const s = r.summary;
  requireState((await api.info()).ID === s.engineId, '引擎身份不同，请重新连接原引擎');
  const old = await api.container<RecreationInspect>(s.originalId);
  const backup = previousName(r.id);
  requireState(
    old.Id === s.originalId &&
      old.Image === s.originalImage &&
      [s.name, backup].includes(old.Name.slice(1)),
    '原实例已删除、改名或身份不符，请手动核对',
  );
  const current = await api.byName<RecreationInspect>(s.name);
  const staged = await api.byName<RecreationInspect>(candidateName(r.id));
  const candidate = [current, staged].find((c) => c && owns(c, r));
  // A closed socket is not a negative acknowledgement. Give the daemon time to
  // finish a dispatched create or stop before treating an unchanged observation as final.
  if (r.updatedAt !== undefined && Date.now() - r.updatedAt < 180_000) {
    requireState(
      !(r.step === 'CREATING' && !candidate && !r.candidateId),
      '创建请求回执丢失，暂未观察到候选，请三分钟后核对并恢复',
    );
    requireState(
      !(r.step === 'STOPPING' && old.State.Running),
      '停止请求回执丢失，旧容器可能仍在退出，请三分钟后核对并恢复',
    );
  }
  if (r.candidateId && !candidate) {
    // If an administrator renamed our candidate, it might still be serving the application.
    const known = await api.byName<RecreationInspect>(r.candidateId);
    requireState(!known, '候选仍存在但名称已变化，请人工核对');
  }
  if (candidate) {
    if (!r.candidateId) await discovered?.(candidate.Id);
    if (candidate.State.Running) await api.control(candidate.Id, 'STOP');
    await api.removeStopped(candidate.Id);
  }
  if (!r.cutover) return 'UNCHANGED';
  requireState(
    !current || current.Id === s.originalId || (candidate && current.Id === candidate.Id),
    '原名称被其他实例使用，请核对占用者后再次恢复',
  );
  if (old.Name !== '/' + s.name) await api.rename(old.Id, s.name);
  const policy = old.HostConfig.RestartPolicy;
  if (
    (policy?.Name || 'no') !== s.restartPolicy.Name ||
    (policy?.MaximumRetryCount ?? 0) !== s.restartPolicy.MaximumRetryCount
  ) {
    requireState(!policy?.Name || policy.Name === 'no', '旧实例的重启策略已被修改，请人工核对');
    await api.restartPolicy(old.Id, s.restartPolicy);
  }
  if (s.wasRunning && !old.State.Running) await api.control(old.Id, 'START');
  if (!s.wasRunning && old.State.Running) await api.control(old.Id, 'STOP');
  const verified = await api.container<RecreationInspect>(old.Id);
  requireState(
    verified.Id === s.originalId &&
      verified.Name === '/' + s.name &&
      (s.wasRunning
        ? verified.State.Status === 'running'
        : ['created', 'exited'].includes(verified.State.Status)),
    '旧容器的名称或运行状态尚未恢复',
  );
  return s.wasRunning ? 'RESTORED_RUNNING' : 'RESTORED_STOPPED';
}
