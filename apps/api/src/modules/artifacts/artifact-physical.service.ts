import { DockerEngine, withLocalEngine } from '../../infrastructure/docker/engine';
import {
  inspectImage,
  tagImage,
  imageUsers,
  removeImage,
  imageProgress,
} from '../../infrastructure/docker/images';
import { BadRequestException, ConflictException, Injectable } from '@nestjs/common';
import { createHash, createHmac } from 'node:crypto';
import {
  copyFile,
  cp,
  lstat,
  mkdir,
  mkdtemp,
  readFile,
  realpath,
  rename,
  rm,
  writeFile,
} from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { basename, dirname, isAbsolute, join, posix, relative, resolve, sep } from 'node:path';
import { dataDirectory, encryptionKey } from '../../core/config';
import { ProcessRunnerService } from '../../infrastructure/build-runner/process-runner.service';
import { transferArtifactDirect } from '../../infrastructure/ssh/direct-artifact-transfer';
import { SshService, type SshTarget } from '../../infrastructure/ssh/ssh.service';
import { CredentialsService } from '../credentials/credentials.service';
import type { FlowWorkspace } from '../execution-graphs/flow-workspace-paths';
import { relativePath, shellQuote as q } from '../pipelines/pipeline.validation';
import { checkRegistryManifest } from '../registries/registry-connection';
import { RegistriesService } from '../registries/registries.service';
import { ServersService } from '../servers/servers.service';
import {
  artifactPathDigest,
  InvalidArtifactObject,
  linuxArtifactDigest,
  type ArtifactDigest,
  type PathArtifactKind,
} from './artifact-physical-paths';
import {
  checkLocalWorkspaceArtifact,
  checkRemoteWorkspaceArtifact,
  checkWorkspaceSelection,
  copyWorkspaceExport,
  workspaceArtifactDigest,
  workspaceArtifactOwner,
  type WorkspaceArtifactLocation,
} from './flow-workspace-artifact';

export interface ArtifactPhysical {
  kind: PathArtifactKind | 'DOCKER_IMAGE';
  collection?: 'WORK_DIRECTORY';
  location: 'SERVER_PATH' | 'BUILDER_PATH' | 'DOCKER_ENGINE' | 'REGISTRY';
  owner: 'MANAGED' | 'EXTERNAL';
  serverId?: string;
  hostKeyFingerprint?: string;
  builderId?: string;
  path?: string;
  fileName?: string;
  sha256?: string;
  sizeBytes?: number;
  imageId?: string;
  platform?: string;
  engineId?: string;
  imageReference?: string;
  registryId?: string;
  digest?: string;
  publishedImage?: {
    registryId: string;
    registryUrl: string;
    reference: string;
    digest: string;
  };
  ownerToken?: string;
  workspace?: WorkspaceArtifactLocation;
  sourceRelativePath?: string;
  snapshotRunId?: string;
  snapshotMode?: 'FULL' | 'FILTERED';
}
export type ArtifactVerification = {
  status: 'AVAILABLE' | 'MISSING' | 'CHANGED' | 'UNVERIFIABLE';
  reason?: string;
};
export type ArtifactRemoval = { status: 'DELETED' | 'RETAINED' | 'RETRY'; reason?: string };

export type WorkspaceDeploymentArchive = {
  localArchive: string;
  checksum: string;
  sizeBytes: number;
};
export type StagedArtifactArchive = Pick<WorkspaceDeploymentArchive, 'checksum' | 'sizeBytes'> & {
  mode: 'LOCAL' | 'DIRECT' | 'RELAY';
};
type ArchiveReceipt = Pick<StagedArtifactArchive, 'checksum' | 'sizeBytes'>;
type PushImageOptions = {
  registryId: string;
  registryUrl?: string;
  repository?: string;
  tag: string;
};
type DistributedFlowImage = {
  reference: string;
  mode: 'SAME_SERVER' | 'CACHED' | 'REGISTRY' | 'DIRECT' | 'RELAY';
};
type RegisteredFlowImage = ArtifactPhysical &
  Required<
    Pick<
      ArtifactPhysical,
      'imageReference' | 'imageId' | 'platform' | 'engineId' | 'serverId' | 'hostKeyFingerprint'
    >
  >;

interface CollectPathInput {
  workspace: string;
  workingDirectory?: string;
  relativePath: string;
  collection?: 'WORK_DIRECTORY' | 'PATH';
  excludePaths?: readonly string[];
  kind: PathArtifactKind;
  instanceId: string;
  signal?: AbortSignal;
  flowSource?: WorkspaceArtifactLocation;
  fullWorkspace?: boolean;
}

const uuid = /^[a-f0-9]{8}(?:-[a-f0-9]{4}){3}-[a-f0-9]{12}$/i;
const sha256 = /^[a-f0-9]{64}$/;
const imageDigest = /^sha256:[a-f0-9]{64}$/;
const imagePlatform = /^[a-z0-9]+\/[a-z0-9]+$/;
const engineIdentity = /^[A-Za-z0-9:_-]{1,180}$/;
const imageReference = /^[A-Za-z0-9][A-Za-z0-9._:/@-]{0,511}$/;
const repositoryPath =
  /^[a-z0-9]+(?:(?:[._]|__|-+)[a-z0-9]+)*(?:\/[a-z0-9]+(?:(?:[._]|__|-+)[a-z0-9]+)*)*$/;
const maxImageArchiveBytes = 1024 * 1024 * 1024;
const dockerImageFormat = '{{.Id}} {{.Os}}/{{.Architecture}}';
export function isDockerImageReference(value: string) {
  return imageReference.test(value);
}

export function isDockerRegistryRepository(value: string) {
  return value.length <= 255 && repositoryPath.test(value);
}

function isRegisteredFlowImage(physical: ArtifactPhysical): physical is RegisteredFlowImage {
  return (
    physical.kind === 'DOCKER_IMAGE' &&
    physical.location === 'DOCKER_ENGINE' &&
    !!physical.serverId &&
    !!physical.hostKeyFingerprint &&
    imageReference.test(physical.imageReference ?? '') &&
    imageDigest.test(physical.imageId ?? '') &&
    imagePlatform.test(physical.platform ?? '') &&
    engineIdentity.test(physical.engineId ?? '')
  );
}

function publishedFlowImage(physical: ArtifactPhysical) {
  const published = physical.publishedImage;
  if (
    !published ||
    !imageDigest.test(published.digest) ||
    !imageReference.test(published.reference)
  )
    return undefined;
  const prefix = published.registryUrl + '/';
  const suffix = '@' + published.digest;
  if (!published.reference.startsWith(prefix) || !published.reference.endsWith(suffix))
    return undefined;
  const repository = published.reference.slice(prefix.length, -suffix.length);
  return isDockerRegistryRepository(repository) ? published : undefined;
}

export function allowsWorkspaceSnapshotLinks(physical: ArtifactPhysical) {
  return (
    physical.kind === 'DIRECTORY' &&
    physical.collection === 'WORK_DIRECTORY' &&
    physical.sourceRelativePath === '.' &&
    typeof physical.snapshotRunId === 'string' &&
    uuid.test(physical.snapshotRunId) &&
    physical.snapshotMode === 'FULL' &&
    !physical.workspace
  );
}
const managedTag =
  /^veyops-build\/[a-f0-9-]{36}(?:\/[a-f0-9-]{36})?:[a-f0-9]{40,64}-[a-f0-9-]{36}$/;
const fingerprintChanged = '服务器 SSH 指纹与登记时不同';
const reasons: Record<Exclude<ArtifactVerification['status'], 'AVAILABLE'>, string> = {
  MISSING: '已确认产物实物不存在',
  CHANGED: '产物类型、摘要或实际位置已变化',
  UNVERIFIABLE: '无法核对产物，请检查执行端连通性、凭据、权限和所需工具',
};

function outcome(status: ArtifactVerification['status'], reason?: string): ArtifactVerification {
  return { status, ...(status !== 'AVAILABLE' && { reason: reason ?? reasons[status] }) };
}

export function physicalKey(physical: ArtifactPhysical) {
  return createHash('sha256')
    .update(
      JSON.stringify([
        physical.location,
        physical.location === 'REGISTRY'
          ? [physical.registryId, physical.imageReference, physical.digest]
          : [
              physical.serverId ?? physical.builderId,
              physical.location === 'DOCKER_ENGINE'
                ? [physical.engineId, physical.imageId]
                : physical.path,
            ],
      ]),
    )
    .digest('hex');
}

function token(scope: string, instanceId: string) {
  return createHmac('sha256', encryptionKey())
    .update(JSON.stringify(['managed-artifact-v1', scope, instanceId]))
    .digest('hex');
}

function parseDigest(value: string): ArtifactDigest {
  const match = /^([a-f0-9]{64}):([0-9]+)$/.exec(value.trim());
  const sizeBytes = Number(match?.[2]);
  if (!match || !Number.isSafeInteger(sizeBytes)) throw new Error('无法读取产物校验结果');
  return { sha256: match[1]!, sizeBytes };
}

function containedPath(root: string, path: string) {
  const child = relative(root, path);
  return Boolean(child && !isAbsolute(child) && child !== '..' && !child.startsWith('..' + sep));
}

function remotePath(path: string) {
  return posix.isAbsolute(path) && posix.normalize(path) === path && !/[\x00-\x1f\x7f]/.test(path);
}

function hasErrno(error: unknown, ...codes: string[]) {
  return error instanceof Error && codes.includes((error as NodeJS.ErrnoException).code ?? '');
}

function ensureCollection(input: CollectPathInput) {
  if (!uuid.test(input.instanceId) || !['FILE', 'DIRECTORY'].includes(input.kind))
    throw new BadRequestException('登记实例或实物类型无效');
  const snapshot = input.collection === 'WORK_DIRECTORY';
  if (snapshot && input.kind !== 'DIRECTORY')
    throw new BadRequestException('工作目录须登记为目录产物');
  const directory = posix.normalize(relativePath(input.workingDirectory || '.')).replace(/\/$/, '');
  const path = snapshot
    ? '.'
    : posix.normalize(relativePath(input.relativePath)).replace(/\/$/, '');
  if (!snapshot && path === '.') throw new BadRequestException('请指定要收集的文件或子目录');
  const excluded = (input.excludePaths ?? []).map((value) =>
    posix.normalize(relativePath(value)).replace(/\/$/, ''),
  );
  if (excluded.includes('.')) throw new BadRequestException('排除项须在工作目录内');
  return { directory, path, snapshot, excluded };
}

function snapshotEntry(name: string) {
  return !['.git', '.veyops', '.env'].includes(name) && !name.startsWith('.env.');
}

export function artifactSelection(physical: ArtifactPhysical | undefined, configured?: string) {
  if (!configured && physical?.collection === 'WORK_DIRECTORY' && !physical.snapshotRunId)
    throw new ConflictException('请选择工作目录快照中的子路径，或填写 . 使用整个目录');
  if (!configured) return '.';
  const path = posix.normalize(relativePath(configured)).replace(/\/$/, '');
  if (
    !physical ||
    physical.kind === 'DOCKER_IMAGE' ||
    (path !== '.' && physical.kind !== 'DIRECTORY')
  )
    throw new ConflictException('所选子路径要求可验证的文件或目录产物');
  return path;
}

const remoteArtifactRoot = String.raw`
home=$(realpath -e -- "$HOME")
root="$home/.veyops/artifacts"
if [[ -L "$home/.veyops" || -L "$root" ]]; then exit 45; fi
`;

const remoteSlotCheck = String.raw`
if [[ -L "$slot" || -L "$slot/.owner" || -L "$slot/payload" ]]; then exit 45; fi
if [[ ! -e "$root" ]]; then exit 44; fi
[[ -r "$root" && -x "$root" ]] || exit 1
if [[ ! -e "$slot" ]]; then exit 44; fi
[[ -d "$slot" && -r "$slot" && -x "$slot" ]] || exit 1
[[ "$(realpath -e -- "$slot")" == "$slot" ]] || exit 45
[[ -f "$slot/.owner" ]] || exit 45
[[ "$(cat -- "$slot/.owner")" == "$owner" ]] || exit 45
if [[ ! -e "$slot/payload" ]]; then exit 44; fi
`;

const remoteSelectPath = String.raw`
source="$slot/payload"
if [[ "$selected" != . ]]; then
  source="$source/$selected"
  [[ "$(realpath -e -- "$source")" == "$source" ]] || exit 45
  if [[ -f "$source" ]]; then
    kind=FILE
    name=$(basename -- "$source")
  else
    [[ -d "$source" ]] || exit 45
  fi
  expected=$(artifact_digest "$kind" "$source" "${'${snapshotLinks:-no}'}")
fi
`;

@Injectable()
export class ArtifactPhysicalService {
  constructor(
    private readonly ssh: SshService,
    private readonly servers: ServersService,
    private readonly process: ProcessRunnerService,
    private readonly credentials: CredentialsService,
    private readonly registries: RegistriesService,
  ) {}

  private async server(target: SshTarget, script: string, signal?: AbortSignal, timeout = 180) {
    let stdout = '';
    let stderr = '';
    const { exitCode } = await this.ssh.execute(
      target,
      'bash -c ' + q('set -euo pipefail\n' + script),
      {
        timeout,
        signal,
        onData: (text, stream) => {
          if (stream === 'stdout') stdout += text;
          else stderr += text;
        },
      },
    );
    return { exitCode, stdout, stderr };
  }

  async retainFlowWorkspace(input: {
    workspace: FlowWorkspace;
    excludePaths?: string[];
    signal?: AbortSignal;
  }): Promise<ArtifactPhysical> {
    const { runId, path, placement } = input.workspace;
    const target = placement.location === 'TARGET' ? placement.target : undefined;
    if (target && !target.hostKeyFingerprint)
      throw new BadRequestException('目标端留档需要已确认 SSH 指纹');
    const workspace: WorkspaceArtifactLocation = {
      projectSlug: placement.projectSlug,
      runId,
      ...(placement.location === 'TARGET' && { targetRoot: placement.root }),
      ...(input.excludePaths?.length && { excludePaths: input.excludePaths }),
    };
    const ownerToken = workspaceArtifactOwner(workspace, target);
    const physical: ArtifactPhysical = {
      kind: 'DIRECTORY',
      collection: 'WORK_DIRECTORY',
      location: target ? 'SERVER_PATH' : 'BUILDER_PATH',
      owner: 'MANAGED',
      path,
      workspace,
      ownerToken,
      ...(target
        ? { serverId: target.id, hostKeyFingerprint: target.hostKeyFingerprint! }
        : { builderId: 'manager' }),
    };
    try {
      return { ...physical, ...(await this.measureFlowWorkspace(physical, target, input.signal)) };
    } catch (error) {
      if (input.signal?.aborted) throw error;
      throw new ConflictException('执行目录无法验证，留档未登记');
    }
  }

  private async measureFlowWorkspace(
    physical: ArtifactPhysical,
    target?: SshTarget,
    signal?: AbortSignal,
  ) {
    if (target) {
      const probe = await this.server(
        target,
        [this.serverSlot(physical, target), linuxArtifactDigest, 'workspace_digest'].join('\n'),
        signal,
      );
      if (probe.exitCode === 44) throw new ArtifactOutputMissing();
      if (probe.exitCode === 45) throw new InvalidArtifactObject();
      if (probe.exitCode !== 0) throw new Error('执行目录校验失败');
      return parseDigest(probe.stdout);
    }
    await checkLocalWorkspaceArtifact(physical.path!, physical.workspace!, physical.ownerToken!);
    return workspaceArtifactDigest(physical.path!, physical.workspace!, signal);
  }

  async collectServerPath(
    input: CollectPathInput & { target: SshTarget },
  ): Promise<ArtifactPhysical> {
    const { directory, path: declared, snapshot, excluded } = ensureCollection(input);
    if (!remotePath(input.workspace) || !input.target.hostKeyFingerprint)
      throw new BadRequestException('目标端登记需要规范工作区和已确认 SSH 指纹');
    if (input.flowSource) checkWorkspaceSelection(declared, input.flowSource);
    const flowSnapshot = Boolean(input.flowSource && input.kind === 'DIRECTORY');
    const fullWorkspace = Boolean(flowSnapshot && snapshot && input.fullWorkspace);
    const wholeWorkspace = snapshot && input.flowSource;
    const ownerToken = token(input.target.id, input.instanceId);
    const receipt = await this.server(
      input.target,
      [
        'umask 077',
        ...(input.flowSource
          ? [
              checkRemoteWorkspaceArtifact(
                input.workspace,
                input.flowSource,
                workspaceArtifactOwner(input.flowSource, input.target),
                input.target,
              ),
            ]
          : []),
        remoteArtifactRoot,
        linuxArtifactDigest,
        'instance=' + q(input.instanceId),
        'owner=' + q(ownerToken),
        'kind=' + q(input.kind),
        'workspace=' + q(input.workspace),
        'directory=' + q(directory),
        'declared=' + q(declared),
        'snapshot=' + q(snapshot ? 'yes' : 'no'),
        'flowSnapshot=' + q(flowSnapshot ? 'yes' : 'no'),
        'fullSnapshot=' + q(fullWorkspace ? 'yes' : 'no'),
        'excludes=(' +
          excluded.map((path) => q('./' + path.replace(/[\\*?\[\]]/g, '\\$&'))).join(' ') +
          ')',
        String.raw`
mkdir -p -- "$root"
[[ "$(realpath -e -- "$root")" == "$root" ]]
slot="$root/$instance"
lock="$root/.lock-$instance"
[[ ! -L "$lock" ]]
exec 8>>"$lock"
flock -x 8
if [[ -e "$slot" || -L "$slot" ]]; then
  ${remoteSlotCheck}
  [[ -f "$slot/.digest" && ! -L "$slot/.digest" ]] || exit 45
  measured=$(artifact_digest "$kind" "$slot/payload" "$fullSnapshot")
  [[ "$(cat -- "$slot/.digest")" == "$measured" ]] || exit 45
else
  [[ -d "$workspace" && "$(realpath -e -- "$workspace")" == "$workspace" ]]
  workdir="$workspace"
  if [[ "$directory" != . ]]; then workdir="$workspace/$directory"; fi
  if [[ ! -d "$workdir" ]]; then exit 44; fi
  [[ "$(realpath -e -- "$workdir")" == "$workdir" ]] || exit 45
  requested="$workdir"
  if [[ "$declared" != . ]]; then requested="$workdir/$declared"; fi
  if [[ ! -e "$requested" && ! -L "$requested" ]]; then exit 44; fi
  source=$(realpath -e -- "$requested")
  [[ "$source" == "$requested" && ! -L "$requested" ]] || exit 45
  if [[ "$snapshot" == no && "$flowSnapshot" == no ]]; then original=$(artifact_digest "$kind" "$source"); fi
  stage="$root/.staging-$instance"
  [[ ! -L "$stage" ]]
  if [[ -e "$stage" ]]; then
    [[ -d "$stage" && "$(realpath -e -- "$stage")" == "$stage" ]] || exit 45
    if [[ -f "$stage/.owner" && ! -L "$stage/.owner" && "$(cat -- "$stage/.owner")" == "$owner" ]]; then
      rm -rf -- "$stage"
    else
      rmdir -- "$stage" || exit 45
    fi
  fi
  mkdir -- "$stage"
  if [[ "$fullSnapshot" == yes ]]; then trap 'rm -rf -- "$stage"' EXIT; fi
  printf '%s' "$owner" > "$stage/.owner"
  if [[ "$fullSnapshot" == yes ]]; then
    original=$(artifact_digest DIRECTORY "$source" yes) || exit 45
    mkdir -- "$stage/payload"
    tar --hard-dereference -cf - -C "$source" . |
      tar --no-same-owner --no-same-permissions -xf - -C "$stage/payload"
  elif [[ "$snapshot" == yes || "$flowSnapshot" == yes ]]; then
    mkdir -- "$stage/payload"
    selector=( -name .git -o -name .veyops -o -name .env -o -name '.env.*' )
    for exclusion in "${'${excludes[@]}'}"; do selector+=( -o -path "$exclusion" ); done
    if [[ "$flowSnapshot" == yes ]]; then
      if [[ "$snapshot" == no ]]; then
        unsupported=$(cd -- "$source" && find . \( "${'${selector[@]}'}" \) -prune -o ! \( -type f -o -type d \) -printf x -quit)
        [[ -z "$unsupported" ]] || exit 45
      fi
      workspace="$source"
      original=$(workspace_digest)
    fi
    (
      cd -- "$source"
      find . \( "${'${selector[@]}'}" \) -prune -o \( -type f -o -type d \) -print0 |
        tar --null --no-recursion --hard-dereference -T - -cf -
    ) | tar --no-same-owner -xf - -C "$stage/payload"
  else
    cp -a -- "$source" "$stage/payload"
  fi
  measured=$(artifact_digest "$kind" "$stage/payload" "$fullSnapshot")
  if [[ "$snapshot" == no || "$flowSnapshot" == yes ]]; then
    [[ "$measured" == "$original" ]] || exit 45
  fi
  printf '%s' "$measured" > "$stage/.digest"
  mv -T -- "$stage" "$slot"
  if [[ "$fullSnapshot" == yes ]]; then trap - EXIT; fi
fi
printf '%s\n%s\n' "$slot/payload" "$measured"
`,
      ].join('\n'),
      input.signal,
    );
    if (receipt.exitCode === 44) throw new ArtifactOutputMissing();
    if (receipt.exitCode === 45 && fullWorkspace)
      throw new ConflictException('完整工作区快照包含不支持的文件、外部链接或登记时内容发生变化');
    if (receipt.exitCode !== 0)
      throw new ConflictException(
        fullWorkspace ? '完整工作区快照登记失败' : '目标端产物登记失败，已保留待核对的实物',
      );
    const [path, measured] = receipt.stdout.trimEnd().split('\n');
    if (
      !path ||
      !measured ||
      !remotePath(path) ||
      !path.endsWith('/.veyops/artifacts/' + input.instanceId + '/payload')
    )
      throw new Error('目标端登记地址无法验证');
    return {
      kind: input.kind,
      location: 'SERVER_PATH',
      owner: 'MANAGED',
      path,
      ownerToken,
      serverId: input.target.id,
      hostKeyFingerprint: input.target.hostKeyFingerprint,
      ...(snapshot && { collection: 'WORK_DIRECTORY' }),
      ...(input.flowSource && { sourceRelativePath: declared }),
      ...(wholeWorkspace && {
        snapshotRunId: wholeWorkspace.runId,
        snapshotMode: fullWorkspace ? ('FULL' as const) : ('FILTERED' as const),
      }),
      ...(input.kind === 'FILE' && { fileName: posix.basename(declared) }),
      ...parseDigest(measured),
    };
  }

  async collectFlowPath(input: {
    workspace: FlowWorkspace;
    kind: PathArtifactKind;
    relativePath: string;
    instanceId: string;
    excludePaths?: string[];
    fullWorkspace?: boolean;
    signal?: AbortSignal;
  }): Promise<ArtifactPhysical> {
    const { runId, path, placement } = input.workspace;
    if (placement.location !== 'TARGET') throw new BadRequestException('工作区产物需要目标服务器');
    const selected = posix.normalize(relativePath(input.relativePath)).replace(/\/$/, '');
    const wholeWorkspace = input.kind === 'DIRECTORY' && selected === '.';
    const flowSource = {
      runId,
      projectSlug: placement.projectSlug,
      targetRoot: placement.root,
      excludePaths: input.excludePaths,
    };
    const prefix = selected + '/';
    return this.collectServerPath({
      target: placement.target,
      workspace: path,
      kind: input.kind,
      instanceId: input.instanceId,
      relativePath: selected,
      ...(wholeWorkspace && {
        collection: 'WORK_DIRECTORY' as const,
        fullWorkspace: input.fullWorkspace !== false,
      }),
      excludePaths: wholeWorkspace
        ? input.excludePaths
        : input.excludePaths
            ?.filter((entry) => entry.startsWith(prefix))
            .map((entry) => entry.slice(prefix.length)),
      flowSource,
      signal: input.signal,
    });
  }

  async readRetainedFile(
    physical: ArtifactPhysical,
    signal?: AbortSignal,
    maxBytes = 256 * 1024,
  ): Promise<Buffer> {
    if (
      physical.kind !== 'FILE' ||
      physical.location !== 'SERVER_PATH' ||
      !physical.serverId ||
      !Number.isSafeInteger(maxBytes) ||
      maxBytes < 1 ||
      maxBytes > 1024 * 1024 ||
      !sha256.test(physical.sha256 ?? '') ||
      !Number.isSafeInteger(physical.sizeBytes) ||
      physical.sizeBytes! < 0 ||
      physical.sizeBytes! > maxBytes
    )
      throw new ConflictException('文件产物缺少有效校验或超出大小限制');
    const target = await this.servers.get(physical.serverId);
    const result = await this.ssh.execute(
      target,
      'bash -c ' +
        q(
          [
            'set -euo pipefail',
            this.serverSlot(physical, target),
            '[[ -f "$slot/payload" ]] || exit 45',
            'head -c ' + (maxBytes + 1) + ' -- "$slot/payload" | base64 -w0',
          ].join('\n'),
        ),
      { timeout: 30, signal, captureStdout: true },
    );
    const bytes = Buffer.from(result.stdout ?? '', 'base64');
    if (
      result.exitCode !== 0 ||
      bytes.length !== physical.sizeBytes ||
      createHash('sha256').update(bytes).digest('hex') !== physical.sha256
    )
      throw new ConflictException('文件产物内容与登记版本不一致');
    return bytes;
  }

  private async builderRoot(create: boolean) {
    const base = await realpath(dataDirectory);
    const root = join(base, 'artifact-objects');
    if (create)
      await mkdir(root, { mode: 0o700 }).catch((error: unknown) => {
        if (!hasErrno(error, 'EEXIST')) throw error;
      });
    if (!(await lstat(root)).isDirectory() || (await realpath(root)) !== root)
      throw new InvalidArtifactObject();
    return root;
  }

  private async readyBuilderSlot(
    slot: string,
    owner: string,
    kind: PathArtifactKind,
    signal?: AbortSignal,
  ) {
    const marker = join(slot, '.owner');
    const receipt = join(slot, '.digest');
    const identity = await lstat(slot);
    const managedFile = async (path: string) => {
      try {
        return (await lstat(path)).isFile();
      } catch (error) {
        if (hasErrno(error, 'ENOENT')) return false;
        throw error;
      }
    };
    if (
      !identity.isDirectory() ||
      (await realpath(slot)) !== slot ||
      !(await managedFile(marker)) ||
      !(await managedFile(receipt)) ||
      (await readFile(marker, 'utf8')) !== owner
    )
      throw new InvalidArtifactObject();
    const digest = await artifactPathDigest(join(slot, 'payload'), kind, signal);
    if ((await readFile(receipt, 'utf8')) !== digest.sha256 + ':' + digest.sizeBytes)
      throw new InvalidArtifactObject();
    return digest;
  }

  async collectBuilderPath(input: CollectPathInput): Promise<ArtifactPhysical> {
    const { directory, path: declared, snapshot, excluded } = ensureCollection(input);
    const root = await this.builderRoot(true);
    const slot = join(root, input.instanceId);
    const ownerToken = token('manager', input.instanceId);
    const path = join(slot, 'payload');
    let digest: ArtifactDigest;
    const exists = await lstat(slot).catch((error: unknown) => {
      if (hasErrno(error, 'ENOENT')) return undefined;
      throw error;
    });
    if (exists) {
      digest = await this.readyBuilderSlot(slot, ownerToken, input.kind, input.signal);
    } else {
      const workspace = await realpath(input.workspace);
      const workdir = resolve(workspace, directory);
      const requested = resolve(workdir, declared);
      if (
        (!snapshot && !containedPath(workdir, requested)) ||
        workspace !== resolve(input.workspace)
      )
        throw new InvalidArtifactObject();
      const source = await realpath(requested).catch((error: unknown) => {
        if (hasErrno(error, 'ENOENT')) throw new ArtifactOutputMissing();
        throw error;
      });
      if (source !== requested || (await lstat(requested)).isSymbolicLink())
        throw new InvalidArtifactObject();
      const expected = snapshot
        ? undefined
        : await artifactPathDigest(source, input.kind, input.signal);
      const stage = await mkdtemp(join(root, '.staging-' + input.instanceId + '-'));
      try {
        await writeFile(join(stage, '.owner'), ownerToken, { mode: 0o600, flag: 'wx' });
        await cp(source, join(stage, 'payload'), {
          recursive: true,
          force: false,
          errorOnExist: true,
          ...(snapshot && {
            async filter(entry: string) {
              input.signal?.throwIfAborted();
              if (entry === source) return true;
              if (
                !snapshotEntry(basename(entry)) ||
                excluded.includes(relative(source, entry).split(sep).join('/'))
              )
                return false;
              const details = await lstat(entry);
              return details.isFile() || details.isDirectory();
            },
          }),
        });
        const copied = await artifactPathDigest(join(stage, 'payload'), input.kind, input.signal);
        if (
          expected &&
          (expected.sha256 !== copied.sha256 || expected.sizeBytes !== copied.sizeBytes)
        )
          throw new InvalidArtifactObject();
        await writeFile(join(stage, '.digest'), copied.sha256 + ':' + copied.sizeBytes, {
          mode: 0o600,
          flag: 'wx',
        });
        try {
          await rename(stage, slot);
        } catch (error) {
          if (!(await lstat(slot).catch(() => undefined))?.isDirectory()) throw error;
        }
        digest = await this.readyBuilderSlot(slot, ownerToken, input.kind, input.signal);
      } finally {
        if (dirname(stage) === root) await rm(stage, { recursive: true, force: true });
      }
    }
    return {
      kind: input.kind,
      location: 'BUILDER_PATH',
      owner: 'MANAGED',
      path,
      ownerToken,
      builderId: 'manager',
      ...(snapshot && { collection: 'WORK_DIRECTORY' }),
      ...(input.kind === 'FILE' && { fileName: basename(declared) }),
      ...digest,
    };
  }

  private serverSlot(physical: ArtifactPhysical, target: SshTarget) {
    if (
      !physical.path ||
      !remotePath(physical.path) ||
      !physical.ownerToken ||
      !physical.hostKeyFingerprint ||
      !target.hostKeyFingerprint ||
      physical.hostKeyFingerprint !== target.hostKeyFingerprint ||
      physical.serverId !== target.id
    )
      throw new InvalidArtifactObject();
    if (physical.workspace)
      return checkRemoteWorkspaceArtifact(
        physical.path,
        physical.workspace,
        physical.ownerToken,
        target,
      );
    const instance = posix.basename(posix.dirname(physical.path));
    const suffix = '/.veyops/artifacts/' + instance + '/payload';
    if (
      !uuid.test(instance) ||
      !physical.path.endsWith(suffix) ||
      physical.ownerToken !== token(target.id, instance)
    )
      throw new InvalidArtifactObject();
    return [
      remoteArtifactRoot,
      'owner=' + q(physical.ownerToken),
      'slot="$root"/' + q(instance),
      '[[ "$slot/payload" == ' + q(physical.path) + ' ]] || exit 45',
      remoteSlotCheck,
    ].join('\n');
  }

  private async builderSlot(physical: ArtifactPhysical) {
    if (physical.builderId !== 'manager' || !physical.path || !physical.ownerToken)
      throw new InvalidArtifactObject();
    const root = await this.builderRoot(false);
    const slot = dirname(physical.path);
    const instance = basename(slot);
    if (
      dirname(slot) !== root ||
      basename(physical.path) !== 'payload' ||
      !uuid.test(instance) ||
      physical.ownerToken !== token('manager', instance)
    )
      throw new InvalidArtifactObject();
    return slot;
  }

  private engine<T>(
    target: SshTarget | undefined,
    builderId: string | undefined,
    signal: AbortSignal | undefined,
    run: (engine: DockerEngine) => Promise<T>,
  ) {
    if (target) return this.ssh.withDocker(target, { timeout: 60, signal }, run);
    const isolated = builderId === 'manager-webhook';
    const address = isolated
      ? process.env.WEBHOOK_BUILD_DOCKER_SOCKET
      : (process.env.DOCKER_HOST ?? 'unix:///var/run/docker.sock').replace(/^unix:\/\//, '');
    if (
      !address ||
      !address.startsWith('/') ||
      address.includes('..') ||
      (!isolated && process.env.DOCKER_CONTEXT && process.env.DOCKER_CONTEXT !== 'default')
    )
      throw Error('请配置明确的本机 Docker Unix Socket');
    const timeout = AbortSignal.timeout(60000);
    return withLocalEngine(address, signal ? AbortSignal.any([signal, timeout]) : timeout, run);
  }

  private async dockerId(target?: SshTarget, builderId?: string, signal?: AbortSignal) {
    const { ID: id } = await this.engine(target, builderId, signal, (e) =>
      e.json<{ ID: string }>('/info'),
    );
    if (!id || !engineIdentity.test(id)) throw Error('无法读取 Docker 引擎标识');
    return id;
  }

  private async image(
    reference: string,
    target?: SshTarget,
    builderId?: string,
    signal?: AbortSignal,
  ) {
    const inspected = await this.engine(target, builderId, signal, (e) =>
      inspectImage(e, reference),
    );
    if (!inspected) return undefined;
    const imageId = inspected.Id,
      platform = inspected.Os + '/' + inspected.Architecture;
    if (!imageId || !platform || !imageDigest.test(imageId) || !imagePlatform.test(platform))
      throw new Error('Docker 未返回完整镜像标识和平台信息');
    return { imageId, platform };
  }

  async describeImage({
    target,
    reference,
    owner,
    builderId = 'manager',
    signal,
  }: {
    target?: SshTarget;
    reference: string;
    owner: ArtifactPhysical['owner'];
    builderId?: string;
    signal?: AbortSignal;
  }): Promise<ArtifactPhysical> {
    if (
      !imageReference.test(reference) ||
      (owner === 'MANAGED' && !managedTag.test(reference)) ||
      (target && !target.hostKeyFingerprint) ||
      (!target && !['manager', 'manager-webhook'].includes(builderId))
    )
      throw new BadRequestException('镜像引用或构建位置不符合登记规则');
    const engineId = await this.dockerId(target, builderId, signal);
    const image = await this.image(reference, target, builderId, signal);
    if (!image) throw new ArtifactOutputMissing();
    return {
      kind: 'DOCKER_IMAGE',
      location: 'DOCKER_ENGINE',
      owner,
      ...image,
      engineId,
      imageReference: reference,
      ...(target
        ? { serverId: target.id, hostKeyFingerprint: target.hostKeyFingerprint! }
        : { builderId }),
    };
  }

  async describeFlowImage(
    reference: string,
    builderId: 'manager' | 'manager-webhook',
    target?: SshTarget,
    signal?: AbortSignal,
    built?: { reference: string; id: string },
  ) {
    if (!isDockerImageReference(reference)) throw new BadRequestException('镜像引用无效');
    if (built) {
      const original = await this.describeImage({
        target,
        reference: built.reference,
        owner: 'MANAGED',
        builderId,
        signal,
      });
      if (!imageDigest.test(built.id) || original.imageId !== built.id)
        throw new ConflictException('镜像 ID 与本次 Docker 构建完成时不一致');
      const existing = await this.image(reference, target, builderId, signal);
      if (existing && existing.imageId !== built.id)
        throw new ConflictException('本次镜像 Tag 已指向其他镜像 ID');
      if (!existing) {
        await this.engine(target, builderId, signal, (e) => tagImage(e, built.id, reference));
      }
    }
    const image = await this.describeImage({
      target,
      reference,
      owner: 'EXTERNAL',
      builderId,
      signal,
    });
    if (built && image.imageId !== built.id)
      throw new ConflictException('镜像 Tag 与确认的 Image ID 不一致');
    return image;
  }

  async pushFlowImage(
    physical: ArtifactPhysical,
    target: SshTarget,
    options: PushImageOptions,
    signal?: AbortSignal,
  ): Promise<ArtifactPhysical> {
    if (
      !isRegisteredFlowImage(physical) ||
      (await this.verify(physical, target, signal)).status !== 'AVAILABLE'
    )
      throw new ConflictException('产物镜像与构建服务器上的实物不一致');
    const registry = await this.registries.get(options.registryId);
    const host = registry.registryUrl;
    if (
      (options.registryUrl && host !== options.registryUrl) ||
      (!/[.:]/.test(host) && host !== 'localhost')
    )
      throw new ConflictException('镜像仓库地址已变化或无法用作 Docker 仓库地址');
    const untagged = physical.imageReference.split('@', 1)[0]!;
    const repository = options.repository ?? untagged.replace(/:[^/:]+$/, '');
    const fingerprint = createHash('sha256')
      .update(physical.imageReference)
      .digest('hex')
      .slice(0, 12);
    const tag = `${options.tag}-${fingerprint}`;
    const reference = `${host}/${repository}:${tag}`;
    if (
      !isDockerRegistryRepository(repository) ||
      !/^[A-Za-z0-9_][A-Za-z0-9_.-]{0,127}$/.test(tag) ||
      !imageReference.test(reference)
    )
      throw new ConflictException('镜像仓库路径或版本标签无效');
    const auth = await this.registryAuth(registry);
    const digest = await this.ssh.withDocker(target, { timeout: 300, signal }, async (engine) => {
      if ((await engine.json<{ ID: string }>('/info')).ID !== physical.engineId)
        throw new ConflictException('Docker 引擎与登记时不同');
      await this.ensureImageTag(engine, physical, reference);
      const result = await imageProgress(
        engine,
        '/images/' +
          encodeURIComponent(host + '/' + repository) +
          '/push?' +
          new URLSearchParams({ tag }),
        auth,
      );
      if (!result) throw new ConflictException('镜像推送未返回可验证的 Digest');
      return result;
    });
    return {
      ...physical,
      publishedImage: {
        registryId: registry.id,
        registryUrl: host,
        reference: `${host}/${repository}@${digest}`,
        digest,
      },
    };
  }

  async materializeFlowImage(
    physical: ArtifactPhysical,
    target: SshTarget,
    signal = new AbortController().signal,
  ): Promise<DistributedFlowImage> {
    signal.throwIfAborted();
    if (!isRegisteredFlowImage(physical) || !target.hostKeyFingerprint)
      throw new ConflictException('产物没有可分发的已登记 Docker 镜像');
    const { imageReference: reference } = physical;
    const sameServer = physical.serverId === target.id;
    if (sameServer && physical.hostKeyFingerprint !== target.hostKeyFingerprint)
      throw new ConflictException(fingerprintChanged);
    const engineId = await this.dockerId(target, undefined, signal);
    if (sameServer && engineId !== physical.engineId)
      throw new ConflictException('Docker 引擎与登记时不同');
    const version = await this.engine(target, undefined, signal, (e) =>
      e.json<{ Os: string; Arch: string }>('/version'),
    );
    if (version.Os + '/' + version.Arch !== physical.platform)
      throw new ConflictException('目标端 Docker 引擎平台与产物镜像不一致');
    const current = await this.image(reference, target, undefined, signal);
    if (current) {
      if (current.imageId !== physical.imageId || current.platform !== physical.platform)
        throw new ConflictException('目标端镜像标签已指向不同的镜像');
      return { reference, mode: sameServer ? 'SAME_SERVER' : 'CACHED' };
    }
    const published = publishedFlowImage(physical);
    if (published && (await this.pullPublishedImage(physical, published, target, engineId, signal)))
      return { reference, mode: 'REGISTRY' };
    signal.throwIfAborted();
    if (sameServer) throw new ConflictException('本机已登记的镜像不存在，且无法从镜像仓库恢复');
    const source = await this.servers.get(physical.serverId);
    if ((await this.verify(physical, source, signal)).status !== 'AVAILABLE') {
      signal.throwIfAborted();
      throw new ConflictException('镜像仓库不可用，且无法验证构建服务器上的镜像');
    }
    const mode = await this.withImageStage(source, signal, async (sourceStage) => {
      const staged = sourceStage + '/image.tar.gz';
      const receipt = await this.exportRegisteredImage(physical, source, staged, signal);
      return this.withImageStage(target, signal, async (targetStage) => {
        const archive = targetStage + '/image.tar.gz';
        const { mode } = await this.transferServerArchive(
          source,
          staged,
          target,
          archive,
          receipt,
          signal,
        );
        const loaded = await this.server(
          target,
          [
            `[[ "$(docker info --format ${q('{{.ID}}')})" == ${q(engineId)} ]]`,
            `archive=${q(archive)}`,
            '[[ -f "$archive" && ! -L "$archive" ]]',
            `[[ "$(stat -c %s -- "$archive")" == ${receipt.sizeBytes} ]]`,
            'actual=$(sha256sum -- "$archive"); actual=${actual%% *}',
            `[[ "$actual" == ${q(receipt.checksum)} ]]`,
            'docker image load --input "$archive" >/dev/null',
            this.safeImageTag('docker', physical, reference),
          ].join('\n'),
          signal,
          300,
        );
        if (loaded.exitCode !== 0)
          throw new ConflictException('目标端镜像归档校验、导入或标签绑定失败');
        return mode;
      });
    });
    return { reference, mode };
  }

  async verifyFlowImage(physical: ArtifactPhysical, target?: SshTarget, signal?: AbortSignal) {
    const local = await this.verify(physical, target, signal);
    const published = publishedFlowImage(physical);
    if (local.status === 'AVAILABLE' || !published) return local;
    const mirror = await this.verifyRegistry(
      {
        kind: 'DOCKER_IMAGE',
        location: 'REGISTRY',
        owner: 'EXTERNAL',
        registryId: published.registryId,
        digest: published.digest,
        imageReference: published.reference,
      },
      signal,
    );
    return mirror.status === 'AVAILABLE' ? mirror : local;
  }

  async verifyCachedFlowImage(physical: ArtifactPhysical, target: SshTarget, signal?: AbortSignal) {
    if (
      !isRegisteredFlowImage(physical) ||
      !target.hostKeyFingerprint ||
      physical.serverId === target.id
    )
      return false;
    try {
      const image = await this.image(physical.imageReference, target, undefined, signal);
      return image?.imageId === physical.imageId && image.platform === physical.platform;
    } catch {
      signal?.throwIfAborted();
      return false;
    }
  }

  private async pullPublishedImage(
    physical: RegisteredFlowImage,
    published: NonNullable<ArtifactPhysical['publishedImage']>,
    target: SshTarget,
    engineId: string,
    signal: AbortSignal,
  ) {
    try {
      const registry = await this.registries.get(published.registryId);
      if (registry.registryUrl !== published.registryUrl) return false;
      const auth = await this.registryAuth(registry);
      return await this.ssh.withDocker(target, { timeout: 120, signal }, async (engine) => {
        if ((await engine.json<{ ID: string }>('/info')).ID !== engineId) return false;
        await imageProgress(
          engine,
          '/images/create?' +
            new URLSearchParams({ fromImage: published.reference, platform: physical.platform }),
          auth,
        );
        const image = await inspectImage(engine, published.reference);
        if (
          image?.Id !== physical.imageId ||
          image.Os + '/' + image.Architecture !== physical.platform
        )
          return false;
        await this.ensureImageTag(engine, physical, physical.imageReference);
        return true;
      });
    } catch {
      signal.throwIfAborted();
      return false;
    }
  }

  private async ensureImageTag(
    engine: DockerEngine,
    physical: RegisteredFlowImage,
    reference: string,
  ) {
    const src = await inspectImage(engine, physical.imageId);
    if (src?.Id !== physical.imageId || src.Os + '/' + src.Architecture !== physical.platform)
      throw Error('镜像身份或平台已变化');
    const dest = await inspectImage(engine, reference);
    if (dest && dest.Id !== src.Id) throw Error('目标标签已指向其他镜像');
    if (!dest) await tagImage(engine, src.Id, reference);
    if ((await inspectImage(engine, reference))?.Id !== src.Id) throw Error('镜像标签核验失败');
  }

  async registryAuth(registry?: Awaited<ReturnType<RegistriesService['get']>>) {
    if (!registry?.credentialId) return Buffer.from('{}').toString('base64url');
    const { username, password } = await this.credentials.decrypt(registry.credentialId);
    if (
      !username ||
      !password ||
      username.includes(':') ||
      username.length + password.length > 4096
    )
      throw new ConflictException('镜像仓库凭据无效');
    return Buffer.from(
      JSON.stringify({ username, password, serveraddress: registry.registryUrl }),
    ).toString('base64url');
  }

  async writeRegistryConfig(
    target: SshTarget,
    stage: string,
    registry: Awaited<ReturnType<RegistriesService['get']>>,
    signal?: AbortSignal,
  ) {
    if (!registry.credentialId) return;
    const { username, password } = await this.credentials.decrypt(registry.credentialId);
    if (
      !username ||
      !password ||
      username.includes(':') ||
      username.length + password.length > 4096
    )
      throw new ConflictException('镜像仓库凭据缺少有效的用户名和密码');
    const auth = Buffer.from(`${username}:${password}`).toString('base64');
    const host = registry.registryUrl;
    const authKey = ['docker.io', 'index.docker.io', 'registry-1.docker.io'].includes(host)
      ? 'https://index.docker.io/v1/'
      : host;
    await this.ssh.uploadContent(
      target,
      JSON.stringify({ auths: { [authKey]: { auth } } }),
      stage + '/config.json',
      { timeout: 30, mode: 0o600, signal },
    );
  }

  private safeImageTag(docker: string, physical: RegisteredFlowImage, reference: string) {
    const inspect = `${docker} image inspect --format ${q(dockerImageFormat)} --`;
    const expected = q(physical.imageId + ' ' + physical.platform);
    return [
      `[[ "$(${inspect} ${q(physical.imageId)})" == ${expected} ]]`,
      `existing=$(${inspect} ${q(reference)} 2>/dev/null || true)`,
      `[[ -z "$existing" || "$existing" == ${expected} ]]`,
      `${docker} image tag ${q(physical.imageId)} ${q(reference)}`,
      `[[ "$(${inspect} ${q(reference)})" == ${expected} ]]`,
    ].join('\n');
  }

  async withDockerImageArchive<T>(
    source: SshTarget,
    reference: string,
    expectedId: string,
    signal: AbortSignal,
    use: (archive: string, receipt: ArchiveReceipt, platform: string) => Promise<T>,
  ) {
    const physical = await this.describeImage({
      target: source,
      reference,
      owner: 'EXTERNAL',
      signal,
    });
    if (!isRegisteredFlowImage(physical) || physical.imageId !== expectedId)
      throw new ConflictException('来源镜像身份已变化，请刷新清单');
    return this.withImageStage(source, signal, async (directory) => {
      const archive = directory + '/image.tar.gz';
      const receipt = await this.exportRegisteredImage(physical, source, archive, signal);
      return use(archive, receipt, physical.platform);
    });
  }

  private async exportRegisteredImage(
    physical: RegisteredFlowImage,
    source: SshTarget,
    archive: string,
    signal: AbortSignal,
  ): Promise<ArchiveReceipt> {
    const result = await this.server(
      source,
      [
        `[[ "$(docker info --format ${q('{{.ID}}')})" == ${q(physical.engineId)} ]]`,
        `[[ "$(docker image inspect --format ${q(dockerImageFormat)} -- ${q(physical.imageReference)})" == ${q(physical.imageId + ' ' + physical.platform)} ]]`,
        `ulimit -f ${maxImageArchiveBytes / 1024}`,
        `archive=${q(archive)}`,
        'umask 077',
        `docker image save ${q(physical.imageId)} | gzip -1 > "$archive"`,
        'hash=$(sha256sum -- "$archive"); hash=${hash%% *}',
        'printf "%s:%s\\n" "$hash" "$(stat -c %s -- "$archive")"',
      ].join('\n'),
      signal,
      300,
    );
    if (result.exitCode !== 0)
      throw new ConflictException('构建服务器无法导出镜像，或镜像归档超过 1 GiB');
    const { sha256: checksum, sizeBytes } = parseDigest(result.stdout);
    if (sizeBytes < 1 || sizeBytes > maxImageArchiveBytes)
      throw new ConflictException('导出的镜像归档大小无效');
    return { checksum, sizeBytes };
  }

  async withImageStage<T>(
    target: SshTarget,
    signal: AbortSignal | undefined,
    use: (directory: string) => Promise<T>,
  ) {
    const stage = await this.server(
      target,
      [
        'umask 077',
        remoteArtifactRoot,
        'mkdir -p -- "$root"',
        '[[ "$(realpath -e -- "$root")" == "$root" ]]',
        'mktemp -d "$root/.image-XXXXXXXX"',
      ].join('\n'),
      signal,
      30,
    );
    const directory = stage.stdout.trim();
    if (
      stage.exitCode !== 0 ||
      !remotePath(directory) ||
      !/\/\.veyops\/artifacts\/\.image-[A-Za-z0-9]{8}$/.test(directory)
    )
      throw new ConflictException('无法准备镜像操作的临时目录');
    try {
      return await use(directory);
    } finally {
      await this.server(target, 'rm -rf -- ' + q(directory), undefined, 30).catch(() => undefined);
    }
  }

  async verify(
    physical: ArtifactPhysical,
    target?: SshTarget,
    signal?: AbortSignal,
  ): Promise<ArtifactVerification> {
    try {
      if (physical.serverId) {
        target ??= await this.servers.get(physical.serverId);
        if (
          target.id !== physical.serverId ||
          !physical.hostKeyFingerprint ||
          target.hostKeyFingerprint !== physical.hostKeyFingerprint
        )
          return outcome('CHANGED', fingerprintChanged);
      } else if (target && physical.location !== 'REGISTRY') {
        return outcome('CHANGED', '产物实物不在当前指定目标');
      }
      if (physical.location === 'REGISTRY') return this.verifyRegistry(physical, signal);
      if (physical.location === 'DOCKER_ENGINE') {
        if (
          !physical.imageId ||
          !imageDigest.test(physical.imageId) ||
          !physical.platform ||
          !imagePlatform.test(physical.platform) ||
          !physical.engineId
        )
          return outcome('CHANGED');
        if ((await this.dockerId(target, physical.builderId, signal)) !== physical.engineId)
          return outcome('CHANGED', 'Docker 引擎与登记时不同');
        const reference = physical.imageReference;
        if (!reference || !imageReference.test(reference)) return outcome('CHANGED');
        const current = await this.image(reference, target, physical.builderId, signal);
        if (!current) return outcome('MISSING', '已登记的镜像引用不存在');
        return outcome(
          current.imageId === physical.imageId && current.platform === physical.platform
            ? 'AVAILABLE'
            : 'CHANGED',
          current.imageId === physical.imageId ? undefined : '镜像引用已指向不同的 Image ID',
        );
      }
      if (physical.kind === 'DOCKER_IMAGE' || !physical.sha256 || !sha256.test(physical.sha256))
        return outcome('CHANGED');
      let measured: ArtifactDigest;
      if (physical.workspace && (target || physical.location === 'BUILDER_PATH')) {
        measured = await this.measureFlowWorkspace(physical, target, signal);
      } else if (physical.location === 'SERVER_PATH' && target) {
        const probe = await this.server(
          target,
          [
            this.serverSlot(physical, target),
            linuxArtifactDigest,
            'artifact_digest ' +
              q(physical.kind) +
              ' "$slot/payload" ' +
              (allowsWorkspaceSnapshotLinks(physical) ? 'yes' : 'no'),
          ].join('\n'),
          signal,
        );
        if (probe.exitCode === 44) return outcome('MISSING');
        if (probe.exitCode === 45) return outcome('CHANGED');
        if (probe.exitCode !== 0) return outcome('UNVERIFIABLE');
        measured = parseDigest(probe.stdout);
      } else if (physical.location === 'BUILDER_PATH') {
        const slot = await this.builderSlot(physical);
        measured = await this.readyBuilderSlot(slot, physical.ownerToken!, physical.kind, signal);
      } else {
        return outcome('UNVERIFIABLE');
      }
      return outcome(
        measured.sha256 === physical.sha256 && measured.sizeBytes === physical.sizeBytes
          ? 'AVAILABLE'
          : 'CHANGED',
      );
    } catch (error) {
      if (error instanceof ArtifactOutputMissing) return outcome('MISSING');
      if (error instanceof InvalidArtifactObject) return outcome('CHANGED');
      if (physical.location === 'BUILDER_PATH' && hasErrno(error, 'ENOENT'))
        return outcome('MISSING');
      return outcome('UNVERIFIABLE');
    }
  }

  private async verifyRegistry(physical: ArtifactPhysical, signal?: AbortSignal) {
    if (
      physical.kind !== 'DOCKER_IMAGE' ||
      !physical.registryId ||
      !physical.imageReference ||
      !physical.digest ||
      !imageDigest.test(physical.digest)
    )
      return outcome('CHANGED');
    try {
      const registry = await this.registries.get(physical.registryId);
      const prefix = registry.registryUrl + '/';
      const suffix = '@' + physical.digest;
      if (!physical.imageReference.startsWith(prefix) || !physical.imageReference.endsWith(suffix))
        return outcome('CHANGED', '镜像仓库地址或 Digest 与登记值不一致');
      const repository = physical.imageReference.slice(prefix.length, -suffix.length);
      let login: { username: string; password: string } | undefined;
      if (registry.credentialId) {
        const { username, password } = await this.credentials.decrypt(registry.credentialId);
        if (!username || !password || username.includes(':')) return outcome('UNVERIFIABLE');
        login = { username, password };
      }
      return outcome(
        await checkRegistryManifest(
          registry.registryUrl,
          repository,
          physical.digest,
          login,
          signal,
        ),
      );
    } catch {
      return outcome('UNVERIFIABLE');
    }
  }

  async stageServerArchive(
    physical: ArtifactPhysical,
    target: SshTarget,
    archive: string,
    signal?: AbortSignal,
    configuredPath?: string,
  ) {
    const name = physical.kind === 'FILE' ? (physical.fileName ?? 'artifact') : 'payload';
    if (
      physical.location !== 'SERVER_PATH' ||
      physical.kind === 'DOCKER_IMAGE' ||
      !remotePath(archive) ||
      !physical.sha256 ||
      !sha256.test(physical.sha256) ||
      !name ||
      name === '.' ||
      name === '..' ||
      posix.basename(name) !== name ||
      /[\x00-\x1f\x7f]/.test(name)
    )
      throw new ConflictException('无法将该产物应用到当前服务器');
    const selected = artifactSelection(physical, configuredPath);
    try {
      if (physical.workspace) checkWorkspaceSelection(selected, physical.workspace);
    } catch {
      throw new ConflictException('产物中找不到已选子路径，或该路径无法发布');
    }
    const receipt = await this.server(
      target,
      [
        'umask 077',
        this.serverSlot(physical, target),
        linuxArtifactDigest,
        'expected=' + q(physical.sha256 + ':' + physical.sizeBytes),
        'archive=' + q(archive),
        'name=' + q(name),
        'kind=' + q(physical.kind),
        'snapshotLinks=' + (allowsWorkspaceSnapshotLinks(physical) ? 'yes' : 'no'),
        'selected=' + q(selected),
        String.raw`
parent=$(dirname -- "$archive")
[[ "$(realpath -e -- "$parent")" == "$parent" && ! -e "$archive" && ! -L "$archive" ]]
stage=$(mktemp -d "$parent/.pickup-XXXXXXXX")
trap 'rm -rf -- "$stage"' EXIT
`,
        physical.workspace
          ? String.raw`
slot="$stage/export"
mkdir -p -- "$slot/payload"
workspace_copy "$slot/payload"
`
          : '',
        String.raw`
[[ "$(artifact_digest "$kind" "$slot/payload" "$snapshotLinks")" == "$expected" ]] || exit 45
${remoteSelectPath}
mkdir -- "$stage/files"
cp -a -- "$source" "$stage/files/$name"
[[ "$(artifact_digest "$kind" "$stage/files/$name" "$snapshotLinks")" == "$expected" ]] || exit 45
if [[ "$kind" == DIRECTORY ]]; then
  tar --hard-dereference -czf "$stage/.payload.tar.gz" -C "$stage/files/$name" .
else
  tar -czf "$stage/.payload.tar.gz" -C "$stage/files" -- "$name"
fi
ln -- "$stage/.payload.tar.gz" "$archive"
printf '%s:%s\n' "$(checksum "$archive")" "$(stat -c '%s' -- "$archive")"
`,
      ].join('\n'),
      signal,
    );
    if (receipt.exitCode !== 0)
      throw new ConflictException('目标端产物或所选子路径缺失、已变化或无法归档');
    const { sha256: checksum, sizeBytes } = parseDigest(receipt.stdout);
    return { checksum, sizeBytes };
  }

  async stageBuilderArchive(
    physical: ArtifactPhysical,
    archive: string,
    configuredPath: string | undefined,
    signal?: AbortSignal,
  ) {
    const path = artifactSelection(physical, configuredPath);
    if (physical.location !== 'BUILDER_PATH' || physical.kind === 'DOCKER_IMAGE')
      throw new ConflictException('无法读取管理端文件产物');
    let workspaceStage: string | undefined;
    try {
      if (physical.workspace) {
        checkWorkspaceSelection(path, physical.workspace);
        await checkLocalWorkspaceArtifact(physical.path!, physical.workspace, physical.ownerToken!);
        workspaceStage = await mkdtemp(join(dirname(archive), '.workspace-'));
        await copyWorkspaceExport(
          physical.path!,
          join(workspaceStage, 'payload'),
          physical.workspace,
          signal,
        );
      }
      const slot = workspaceStage ?? (await this.builderSlot(physical));
      const kind = physical.kind;
      const measure = () =>
        workspaceStage
          ? artifactPathDigest(join(slot, 'payload'), kind, signal)
          : this.readyBuilderSlot(slot, physical.ownerToken!, kind, signal);
      const measured = await measure();
      if (measured.sha256 !== physical.sha256 || measured.sizeBytes !== physical.sizeBytes)
        throw new InvalidArtifactObject();
      const source = await this.builderSelection(slot, path);
      const details = await lstat(source);
      if (!details.isFile() && !details.isDirectory()) throw new InvalidArtifactObject();
      const archiveDirectory = details.isDirectory() ? source : dirname(source);
      const entry = details.isDirectory() ? '.' : './' + basename(source);
      const name = path === '.' && details.isFile() ? physical.fileName : undefined;
      const staging = name && (await mkdtemp(join(dirname(archive), '.pickup-')));
      try {
        if (staging && name) {
          if (basename(name) !== name || ['.', '..'].includes(name))
            throw new InvalidArtifactObject();
          await cp(source, join(staging, name), { errorOnExist: true, force: false });
        }
        const packaged = await this.process.run(
          'tar',
          ['-czf', archive, '-C', staging || archiveDirectory, staging ? './' + name : entry],
          { timeout: 180, signal },
        );
        if (packaged.exitCode !== 0) throw new InvalidArtifactObject();
        const after = await measure();
        if (after.sha256 !== measured.sha256 || after.sizeBytes !== measured.sizeBytes)
          throw new InvalidArtifactObject();
        const { sha256: checksum, sizeBytes } = await artifactPathDigest(archive, 'FILE', signal);
        return { checksum, sizeBytes };
      } finally {
        if (staging) await rm(staging, { recursive: true, force: true });
      }
    } catch (error) {
      if (signal?.aborted) throw error;
      if (error instanceof InvalidArtifactObject || hasErrno(error, 'ENOENT'))
        throw new ConflictException('管理端产物或所选子路径缺失、已变化或无法归档');
      throw error;
    } finally {
      if (workspaceStage) await rm(workspaceStage, { recursive: true, force: true });
    }
  }

  private async withArchivedWorkspaceSelection<T>(
    physical: ArtifactPhysical,
    archive: WorkspaceDeploymentArchive,
    path: string,
    recursive: boolean,
    use: (source: string, directory: boolean) => Promise<T>,
    signal?: AbortSignal,
  ) {
    const temporary = await mkdtemp(join(await realpath(tmpdir()), 'veyops-archive-select-'));
    try {
      if (!physical.workspace) throw new InvalidArtifactObject();
      checkWorkspaceSelection(path, physical.workspace);
      const input = join(temporary, 'archive.tar.gz');
      await copyFile(archive.localArchive, input);
      // Read and extract the same private copy so a change to the original cannot affect extraction.
      const digest = await artifactPathDigest(input, 'FILE', signal);
      if (digest.sha256 !== archive.checksum || digest.sizeBytes !== archive.sizeBytes)
        throw new InvalidArtifactObject();
      const root = join(temporary, 'payload');
      await mkdir(root);
      const extracted = await this.process.run(
        'tar',
        [
          '-xzf',
          input,
          '-C',
          root,
          '--no-same-owner',
          '--no-same-permissions',
          ...(recursive ? [] : ['--no-recursion']),
          '--',
          './' + path,
        ],
        { timeout: 180, signal },
      );
      if (extracted.exitCode !== 0) throw new InvalidArtifactObject();
      const source = await this.builderSelection(root, path, true);
      const details = await lstat(source);
      if (!details.isDirectory() && !details.isFile()) throw new InvalidArtifactObject();
      return await use(source, details.isDirectory());
    } catch (error) {
      if (signal?.aborted) throw error;
      if (!(error instanceof InvalidArtifactObject) && !hasErrno(error, 'ENOENT')) throw error;
      throw new ConflictException('归档或所选子路径缺失、已变化或无法读取');
    } finally {
      await rm(temporary, { recursive: true, force: true });
    }
  }

  async verifyArchivedWorkspaceSelection(
    physical: ArtifactPhysical,
    archive: WorkspaceDeploymentArchive,
    configuredPath?: string,
  ) {
    const path = artifactSelection(physical, configuredPath ?? '.');
    if (path !== '.')
      await this.withArchivedWorkspaceSelection(physical, archive, path, false, async () => {});
  }

  async stageArchivedWorkspace(
    physical: ArtifactPhysical,
    archive: WorkspaceDeploymentArchive,
    destination: string,
    configuredPath: string,
    signal?: AbortSignal,
  ) {
    const path = artifactSelection(physical, configuredPath);
    return this.withArchivedWorkspaceSelection(
      physical,
      archive,
      path,
      true,
      async (source, directory) => {
        const packaged = await this.process.run(
          'tar',
          [
            '-czf',
            destination,
            '-C',
            directory ? source : dirname(source),
            directory ? '.' : './' + basename(source),
          ],
          { timeout: 180, signal },
        );
        if (packaged.exitCode !== 0) throw new InvalidArtifactObject();
        const { sha256: checksum, sizeBytes } = await artifactPathDigest(
          destination,
          'FILE',
          signal,
        );
        return { checksum, sizeBytes };
      },
      signal,
    );
  }

  async stageLocalPathArchive(
    physical: ArtifactPhysical,
    archive: string,
    path: string | undefined,
    signal: AbortSignal,
  ) {
    if (physical.location === 'BUILDER_PATH')
      return this.stageBuilderArchive(physical, archive, path, signal);
    return this.withServerPathArchive(physical, path, signal, async (target, remote, receipt) => {
      await this.downloadVerifiedArchive(target, remote, archive, receipt, signal);
      return receipt;
    });
  }

  async stageRemotePathArchive(
    physical: ArtifactPhysical,
    target: SshTarget,
    archive: string,
    path: string | undefined,
    signal: AbortSignal,
  ): Promise<StagedArtifactArchive> {
    if (physical.location === 'SERVER_PATH' && physical.serverId === target.id)
      return {
        ...(await this.stageServerArchive(physical, target, archive, signal, path)),
        mode: 'LOCAL',
      };
    if (!remotePath(archive)) throw new ConflictException('目标归档路径无效');
    if (physical.location === 'BUILDER_PATH')
      return this.relayArchive(target, archive, signal, (local) =>
        this.stageBuilderArchive(physical, local, path, signal),
      );
    return this.withServerPathArchive(physical, path, signal, (producer, staged, receipt) =>
      this.transferServerArchive(producer, staged, target, archive, receipt, signal),
    );
  }

  async relayArchive(
    target: SshTarget,
    archive: string,
    signal: AbortSignal,
    stage: (local: string) => Promise<ArchiveReceipt>,
  ) {
    const temporary = await mkdtemp(join(tmpdir(), 'veyops-artifact-relay-'));
    try {
      const local = join(temporary, 'artifact.tar.gz');
      const receipt = await stage(local);
      const ready = await this.server(
        target,
        [
          'archive=' + q(archive),
          'parent=$(dirname -- "$archive")',
          '[[ "$(realpath -e -- "$parent")" == "$parent" && ! -e "$archive" && ! -L "$archive" ]]',
        ].join('\n'),
        signal,
        30,
      );
      if (ready.exitCode !== 0) throw new ConflictException('目标归档位置不可用');
      await this.ssh.upload(target, local, archive, { timeout: 300, signal });
      return { ...receipt, mode: 'RELAY' as const };
    } finally {
      await rm(temporary, { recursive: true, force: true });
    }
  }

  async transferServerArchive(
    source: SshTarget,
    staged: string,
    target: SshTarget,
    archive: string,
    receipt: ArchiveReceipt,
    signal: AbortSignal,
  ) {
    const direct = await transferArtifactDirect(
      this.ssh,
      { target: source, path: staged },
      { target, path: archive },
      receipt,
      signal,
    );
    if (direct) return { ...receipt, mode: 'DIRECT' as const };
    return this.relayArchive(target, archive, signal, async (local) => {
      await this.downloadVerifiedArchive(source, staged, local, receipt, signal);
      return receipt;
    });
  }

  async downloadVerifiedArchive(
    target: SshTarget,
    remote: string,
    local: string,
    receipt: Pick<StagedArtifactArchive, 'checksum' | 'sizeBytes'>,
    signal: AbortSignal,
  ) {
    await this.ssh.download(target, remote, local, { timeout: 300, signal });
    const measured = await artifactPathDigest(local, 'FILE', signal);
    if (measured.sha256 !== receipt.checksum || measured.sizeBytes !== receipt.sizeBytes)
      throw new ConflictException('分发产物归档校验失败');
  }

  private async withServerPathArchive<T>(
    physical: ArtifactPhysical,
    path: string | undefined,
    signal: AbortSignal,
    use: (
      target: SshTarget,
      remote: string,
      receipt: Pick<StagedArtifactArchive, 'checksum' | 'sizeBytes'>,
    ) => Promise<T>,
  ) {
    if (physical.location !== 'SERVER_PATH' || !physical.serverId)
      throw new ConflictException('产物没有可分发的文件实物');
    const target = await this.servers.get(physical.serverId);
    const stage = await this.server(
      target,
      [
        'umask 077',
        this.serverSlot(physical, target),
        ...(physical.workspace
          ? [
              remoteArtifactRoot,
              'mkdir -p -- "$root"',
              '[[ "$(realpath -e -- "$root")" == "$root" ]]',
            ]
          : []),
        'mktemp -d "$root/.pickup-XXXXXXXX"',
      ].join('\n'),
      signal,
    );
    const directory = stage.stdout.trim();
    if (
      stage.exitCode !== 0 ||
      !remotePath(directory) ||
      !/\/\.veyops\/artifacts\/\.pickup-[a-zA-Z0-9]{8}$/.test(directory)
    )
      throw new ConflictException('无法在产物所在服务器准备分发目录');
    try {
      const remote = directory + '/artifact.tar.gz';
      const receipt = await this.stageServerArchive(physical, target, remote, signal, path);
      return await use(target, remote, receipt);
    } finally {
      await this.server(
        target,
        'rm -f -- ' + q(directory + '/artifact.tar.gz') + '\nrmdir -- ' + q(directory),
      ).catch(() => undefined);
    }
  }

  private async builderSelection(slot: string, path: string, workspace?: boolean) {
    const root = workspace ? slot : join(slot, 'payload');
    const source = resolve(root, path);
    if ((path !== '.' && !containedPath(root, source)) || (await realpath(source)) !== source)
      throw new InvalidArtifactObject();
    return source;
  }

  async verifyPathSelection(physical: ArtifactPhysical | undefined, configuredPath?: string) {
    const path = artifactSelection(physical, configuredPath);
    if (path === '.' || !physical) return;
    try {
      if (physical.workspace) checkWorkspaceSelection(path, physical.workspace);
      if (physical.location === 'BUILDER_PATH') {
        if (physical.workspace) {
          const workspace = physical.path!;
          await checkLocalWorkspaceArtifact(workspace, physical.workspace, physical.ownerToken!);
          const selected = await this.builderSelection(workspace, path, true);
          const details = await lstat(selected);
          if (!details.isDirectory() && !details.isFile()) throw new InvalidArtifactObject();
        } else {
          await this.builderSelection(await this.builderSlot(physical), path);
        }
      } else if (physical.location === 'SERVER_PATH' && physical.serverId) {
        const target = await this.servers.get(physical.serverId);
        const result = await this.server(
          target,
          [
            this.serverSlot(physical, target),
            linuxArtifactDigest,
            'kind=' + q(physical.kind),
            'snapshotLinks=' + (allowsWorkspaceSnapshotLinks(physical) ? 'yes' : 'no'),
            'selected=' + q(path),
            physical.workspace
              ? 'source="$workspace/$selected"; [[ "$(realpath -e -- "$source")" == "$source" && ( -f "$source" || -d "$source" ) ]]'
              : remoteSelectPath,
          ].join('\n'),
        );
        if (result.exitCode !== 0) throw new InvalidArtifactObject();
      } else {
        throw new InvalidArtifactObject();
      }
    } catch (error) {
      if (error instanceof InvalidArtifactObject || hasErrno(error, 'ENOENT'))
        throw new ConflictException('产物中找不到已选子路径，或该路径已变化');
      throw error;
    }
  }

  async remove(
    physical: ArtifactPhysical,
    target?: SshTarget,
    signal?: AbortSignal,
  ): Promise<ArtifactRemoval> {
    if (physical.owner !== 'MANAGED' || physical.location === 'REGISTRY')
      return { status: 'RETAINED', reason: '外部对象只解除维序引用' };
    const state = await this.verify(physical, target, signal);
    if (state.status === 'MISSING') return { status: 'DELETED' };
    if (state.status !== 'AVAILABLE') return { status: 'RETRY', reason: state.reason };
    try {
      if (physical.serverId && !target) target = await this.servers.get(physical.serverId);
      if (physical.workspace) {
        if (physical.location === 'SERVER_PATH' && target) {
          const candidate = await this.server(
            target,
            [
              this.serverSlot(physical, target),
              linuxArtifactDigest,
              'expected=' + q(physical.sha256 + ':' + physical.sizeBytes),
              '[[ "$(workspace_digest)" == "$expected" ]] || exit 45',
              'rm -rf -- "$workspace" "$control"',
            ].join('\n'),
            signal,
          );
          if (candidate.exitCode === 0 || candidate.exitCode === 44) return { status: 'DELETED' };
          return {
            status: 'RETRY',
            reason: candidate.exitCode === 45 ? reasons.CHANGED : reasons.UNVERIFIABLE,
          };
        }
        if (physical.location !== 'BUILDER_PATH') return { status: 'RETRY' };
        const path = physical.path!;
        const control = await checkLocalWorkspaceArtifact(
          path,
          physical.workspace,
          physical.ownerToken!,
        );
        const measured = await workspaceArtifactDigest(path, physical.workspace, signal);
        if (measured.sha256 !== physical.sha256 || measured.sizeBytes !== physical.sizeBytes)
          return { status: 'RETRY', reason: reasons.CHANGED };
        await rm(path, { recursive: true, force: false });
        await rm(control, { recursive: true, force: false });
        return { status: 'DELETED' };
      }
      if (physical.location === 'DOCKER_ENGINE') {
        if (target && target.hostKeyFingerprint !== physical.hostKeyFingerprint)
          return { status: 'RETRY', reason: fingerprintChanged };
        if ((await this.dockerId(target, physical.builderId, signal)) !== physical.engineId)
          return { status: 'RETRY', reason: 'Docker 引擎与登记时不同' };
        return await this.engine(target, physical.builderId, signal, async (engine) => {
          if ((await engine.json<{ ID: string }>('/info')).ID !== physical.engineId)
            return { status: 'RETRY' as const, reason: 'Docker 引擎与登记时不同' };
          const imageId = physical.imageId!;
          const refs = await inspectImage(engine, imageId);
          if (!refs || refs.Id !== imageId)
            return { status: 'RETRY' as const, reason: '镜像引用无法核对' };
          const reference = physical.imageReference;
          if (
            !reference ||
            !managedTag.test(reference) ||
            refs.RepoTags?.length !== 1 ||
            refs.RepoTags[0] !== reference ||
            refs.RepoDigests?.length
          )
            return { status: 'RETAINED' as const, reason: '镜像包含共享标签或仓库引用' };
          if ((await imageUsers(engine, imageId)).length)
            return { status: 'RETAINED' as const, reason: '容器正在引用该镜像' };
          await removeImage(engine, imageId);
          return { status: 'DELETED' as const };
        });
      }
      if (physical.location === 'SERVER_PATH' && target) {
        const candidate = await this.server(
          target,
          [
            this.serverSlot(physical, target),
            linuxArtifactDigest,
            'expected=' + q(physical.sha256 + ':' + physical.sizeBytes),
            '[[ "$(artifact_digest ' +
              q(physical.kind) +
              ' "$slot/payload" ' +
              (allowsWorkspaceSnapshotLinks(physical) ? 'yes' : 'no') +
              ')" == "$expected" ]] || exit 45',
            'rm -rf -- "$slot"',
          ].join('\n'),
          signal,
        );
        if (candidate.exitCode === 0 || candidate.exitCode === 44) return { status: 'DELETED' };
        return {
          status: 'RETRY',
          reason: candidate.exitCode === 45 ? reasons.CHANGED : reasons.UNVERIFIABLE,
        };
      }
      if (physical.location === 'BUILDER_PATH' && physical.kind !== 'DOCKER_IMAGE') {
        const slot = await this.builderSlot(physical);
        const checked = await this.readyBuilderSlot(
          slot,
          physical.ownerToken!,
          physical.kind,
          signal,
        );
        if (checked.sha256 !== physical.sha256 || checked.sizeBytes !== physical.sizeBytes)
          return { status: 'RETRY', reason: reasons.CHANGED };
        await rm(slot, { recursive: true, force: false });
        return { status: 'DELETED' };
      }
      return { status: 'RETRY', reason: reasons.UNVERIFIABLE };
    } catch {
      return { status: 'RETRY', reason: reasons.UNVERIFIABLE };
    }
  }
}

export class ArtifactOutputMissing extends Error {
  constructor() {
    super('声明的构建产物不存在');
  }
}
