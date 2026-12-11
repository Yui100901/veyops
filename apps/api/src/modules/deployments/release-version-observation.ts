import { releaseWorker } from '../pipelines/go-release-worker';
import { DockerResources } from '../../infrastructure/docker/resources';
import { engineRuntimeEvidence } from './engine-runtime-evidence';
import { isUUID } from 'class-validator';
import type { SshService, SshTarget } from '../../infrastructure/ssh/ssh.service';
import type { PipelineSnapshot } from '../pipelines/pipeline.types';
import { shellQuote as q, shellWorkspacePath } from '../pipelines/pipeline.validation';
import type { ComposeReleaseEvidence } from '../service-configs/compose-template-reference';
import type { StandaloneEvidence } from './standalone-version-evidence';
import { graphComposeProject, normalizeReleasePath } from './deployment-scope';
import { dockerImageId, replicaLimit, type ComposeRuntime } from './compose-version-evidence';

export interface ReleaseVersionInput {
  projectId: string;
  serviceId: string;
  environmentId: string;
  deployPath: string | null;
  snapshotJson: string | null;
  composeJson: string | null;
  standalone?: StandaloneEvidence;
}
type ResultStatus = 'MATCH' | 'DRIFT' | 'UNKNOWN';
interface Replica {
  name: string;
  service: string;
  imageId: string;
  expectedImageId: string | null;
  platform: string | null;
  status: ResultStatus;
}
export interface ReleaseVersionObservation {
  status: ResultStatus;
  reason: string;
  expected: string | null;
  actual: string | null;
  replicas?: Replica[];
}

type FileEvidence = { kind: 'FILE'; root: string; version: string; owner: string };
type ImageEvidence = {
  kind: 'COMPOSE' | 'CONTAINER';
  standalone?: StandaloneEvidence;
  project: string;
  engine: string;
  pins: { imageReference: string; imageId: string }[];
  services?: ComposeReleaseEvidence['runtimeImages'];
};

function evidence(input: ReleaseVersionInput): FileEvidence | ImageEvidence | undefined {
  try {
    if (input.standalone && input.composeJson === null) {
      const pin = input.standalone;
      return {
        kind: 'CONTAINER',
        standalone: pin,
        project: pin.name,
        engine: pin.engine,
        pins: [{ imageReference: pin.name, imageId: pin.imageId }],
        services: [{ service: pin.name, imageId: pin.imageId, platform: pin.platform }],
      };
    }
    if (!input.snapshotJson || !input.deployPath) return;
    const snapshot = JSON.parse(input.snapshotJson) as PipelineSnapshot;
    const root = normalizeReleasePath(input.deployPath);
    if (
      snapshot.projectId !== input.projectId ||
      snapshot.serviceId !== input.serviceId ||
      snapshot.environmentId !== input.environmentId ||
      normalizeReleasePath(snapshot.definition.deployPath) !== root
    )
      return;
    if (
      snapshot.definition.artifactType === 'FILE' &&
      (!snapshot.graphDeployment || snapshot.graphDeployment.method === 'FILE')
    ) {
      if (!isUUID(snapshot.releaseKey ?? '')) return;
      return {
        kind: 'FILE',
        root,
        version: snapshot.releaseKey!,
        owner: [input.projectId, input.serviceId, input.environmentId].join(':'),
      };
    }
    if (snapshot.definition.artifactType !== 'DOCKER_IMAGE' || !input.composeJson) return;
    const compose = JSON.parse(input.composeJson) as ComposeReleaseEvidence;
    const project = snapshot.graphDeployment
      ? graphComposeProject(snapshot)
      : 'veyops-' + input.serviceId.slice(0, 8) + '-' + input.environmentId.slice(0, 8);
    if (
      (snapshot.graphDeployment &&
        (snapshot.graphDeployment.method !== 'COMPOSE' ||
          snapshot.graphDeployment.composeProject !== project)) ||
      compose.composeProject !== project ||
      !/^[a-z0-9][a-z0-9_-]{0,127}$/.test(project) ||
      !compose.dockerEngineId ||
      !/^[a-zA-Z0-9:_-]{1,180}$/.test(compose.dockerEngineId)
    )
      return;
    const pins = compose.images?.length ? compose.images : [compose];
    if (
      pins.length > replicaLimit ||
      !pins.every(
        ({ imageReference, imageId }) =>
          typeof imageReference === 'string' &&
          /^[a-zA-Z0-9._:@/-]{1,512}$/.test(imageReference) &&
          dockerImageId.test(imageId),
      )
    )
      return;
    const services = compose.runtimeImages;
    if (
      services &&
      (!services.length ||
        services.length > replicaLimit ||
        services.some(
          (s) =>
            !/^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,127}$/.test(s.service) ||
            !dockerImageId.test(s.imageId) ||
            (s.platform !== null &&
              !/^[a-z0-9_]+\/[a-z0-9_]+(?:\/[a-z0-9_.-]+)?$/.test(s.platform)),
        ))
    )
      return;
    return { kind: 'COMPOSE', project, engine: compose.dockerEngineId, pins, services };
  } catch {
    return;
  }
}

function expectedId(e: FileEvidence | ImageEvidence) {
  if (e.kind === 'FILE') return 'releases/' + e.version;
  return [...new Set(e.services?.map((s) => s.imageId) ?? e.pins.map((p) => p.imageId))].join(', ');
}

export function expectedReleaseVersion(input: ReleaseVersionInput) {
  const e = evidence(input);
  return e ? expectedId(e) : null;
}

function fileCommand(e: FileEvidence) {
  return [
    'set -eu',
    'root=' + shellWorkspacePath(e.root),
    'test "$(realpath -e -- "$root")" = "$root" && test -d "$root" || exit 42',
    'marker="$root/.veyops-managed"',
    'test ! -L "$marker" && test -f "$marker" || exit 42',
    'test "$(stat -c %s -- "$marker")" = ' + q(String(Buffer.byteLength(e.owner))),
    'test "$(cat -- "$marker")" = ' + q(e.owner),
    'test ! -L "$root/releases" && test -d "$root/releases" || exit 42',
    'link=$(readlink -- "$root/current")',
    'version=${link#releases/}',
    'test "$link" = "releases/$version"',
    // Only report a directly contained, non-aliased, existing version directory.
    'case "$version" in ""|*[!a-fA-F0-9-]*) exit 42 ;; esac',
    'test "${#version}" = 36 && test -d "$root/$link" && test "$(realpath -e -- "$root/$link")" = "$root/$link" || exit 42',
    'test "$(readlink -- "$root/current")" = "$link"',
    'printf "VEYOPS_VERSION_FILE=%s\\n" "$version"',
  ].join('\n');
}

function compareRuntime(e: ImageEvidence, current: ComposeRuntime): ReleaseVersionObservation {
  const expected = expectedId(e);
  const pinned = new Map(e.pins.map((p) => [p.imageReference, p.imageId]));
  const byService = new Map(e.services?.map((s) => [s.service, s]));
  const replicas = current.replicas.map(({ name, service, imageId, reference }): Replica => {
    const baseline = byService.get(service);
    // A legacy release can identify a component by its recorded image reference.
    // The comparison itself always uses immutable Docker image configuration IDs.
    const expectedImageId = (e.services ? baseline?.imageId : pinned.get(reference)) ?? null;
    const platform = current.platforms.get(imageId) ?? null;
    const expectedPlatform =
      baseline?.platform ?? (expectedImageId && current.platforms.get(expectedImageId));
    let status: ResultStatus = 'UNKNOWN';
    if (expectedImageId === imageId) {
      // Equal configuration IDs include the platform, but explicit conflicting
      // platform metadata signals inconsistent evidence.
      if (!platform || !expectedPlatform || platform === expectedPlatform) status = 'MATCH';
    } else if (
      expectedImageId &&
      platform &&
      platform === expectedPlatform &&
      !platform.endsWith('/arm')
    )
      status = 'DRIFT';
    return { name, service, imageId, expectedImageId, platform, status };
  });
  const actual = [...new Set(replicas.map((r) => r.imageId))].join(', ') || '未发现运行实例';
  const sampledServices = new Set(replicas.map((r) => r.service));
  const missing = e.services?.filter((s) => !sampledServices.has(s.service)).map((s) => s.service);
  if (missing?.length)
    return {
      status: 'DRIFT',
      expected,
      actual,
      replicas,
      reason: '未发现预期服务的运行实例：' + missing.join('、'),
    };
  if (replicas.some((r) => r.status === 'DRIFT'))
    return {
      status: 'DRIFT',
      expected,
      actual,
      replicas,
      reason: '实例运行的镜像 ID 与此目标的发布记录不同',
    };
  const sampledPins = new Set(replicas.map((r) => r.expectedImageId));
  if (
    !replicas.length ||
    replicas.some((r) => r.status === 'UNKNOWN') ||
    (!e.services && e.pins.some((p) => !sampledPins.has(p.imageId)))
  )
    return {
      status: 'UNKNOWN',
      expected,
      actual,
      replicas,
      reason: '缺少可关联的运行实例或同平台镜像证据',
    };
  return {
    status: 'MATCH',
    expected,
    actual,
    replicas,
    reason: '所有运行实例与此目标记录的不可变镜像 ID 一致',
  };
}

export async function observeReleaseVersion(
  ssh: Pick<SshService, 'execute'> & Partial<Pick<SshService, 'withDocker' | 'withReleaseTarget'>>,
  target: SshTarget,
  input: ReleaseVersionInput,
  signal?: AbortSignal,
): Promise<ReleaseVersionObservation> {
  const e = evidence(input);
  const unknown = (reason: string): ReleaseVersionObservation => ({
    status: 'UNKNOWN',
    expected: e ? expectedId(e) : null,
    actual: null,
    reason,
  });
  if (!e) return unknown('发布记录缺少可核对的版本目录或不可变镜像证据');
  if (
    e.kind === 'CONTAINER' &&
    (e.standalone?.serverId !== target.id || e.standalone.fingerprint !== target.hostKeyFingerprint)
  )
    return unknown('单容器的发布宿主身份与登记证据不一致');
  try {
    if (e.kind !== 'FILE') {
      if (!ssh.withDocker) return unknown('Docker API 不可用');
      return await ssh.withDocker(target, { timeout: 20, signal }, async (engine) => {
        if ((await new DockerResources(engine).info()).ID !== e.engine)
          return unknown('Docker 引擎与发布时不同或不可访问');
        const runtime = await engineRuntimeEvidence(
          engine,
          e.project,
          e.kind === 'CONTAINER',
          e.pins.map((p) => p.imageId),
        );
        return compareRuntime(e, runtime);
      });
    }
    let actual: string | undefined;
    if (process.env.VEYOPS_RELEASE_GO_BINARY) {
      if (!ssh.withReleaseTarget) return unknown('缺少目标服务器连接');
      actual = await ssh.withReleaseTarget(target, { timeout: 20, signal }, (access, deadline) =>
        releaseWorker<string>(
          'file-version',
          { ...access, file: { root: e.root, owner: e.owner } },
          deadline,
        ),
      );
    } else {
      const command = fileCommand(e);
      let bytes = 0;
      const answer = await ssh.execute(target, command, {
        timeout: 20,
        signal,
        captureStdout: true,
        onData(chunk) {
          bytes += Buffer.byteLength(chunk);
          if (bytes > 128 * 1024) throw new Error('观测结果超出限制');
        },
      });
      if (answer.signal || answer.exitCode !== 0)
        return unknown('缺少可验证的归属标记、当前链接或版本目录');
      const output = answer.stdout ?? '';
      actual = /^VEYOPS_VERSION_FILE=([a-f0-9-]{36})$/i.exec(output.trim())?.[1];
    }
    if (!actual || !isUUID(actual)) return unknown('无法确认当前版本目录');
    const matched = actual === e.version;
    return {
      status: matched ? 'MATCH' : 'DRIFT',
      expected: expectedId(e),
      actual: 'releases/' + actual,
      reason: matched ? '当前链接指向此目标已激活的版本目录' : '当前链接指向其他版本目录',
    };
  } catch {
    return unknown('无法连接服务器或未在限定时间内完成核对');
  }
}
