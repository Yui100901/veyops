import { recipeFromBuild } from '../image-rebuilds/build-source';
import { ImageInventoryService } from '../images/image-inventory.service';
import { ServersService } from '../servers/servers.service';
import {
  BadRequestException,
  Body,
  ConflictException,
  Controller,
  Get,
  Header,
  Injectable,
  NotFoundException,
  Optional,
  Param,
  ParseUUIDPipe,
  Post,
  Query,
  Req,
  Res,
  StreamableFile,
} from '@nestjs/common';
import { ArrayMaxSize, ArrayUnique, IsArray, IsOptional, IsUUID } from 'class-validator';
import { createHash, randomUUID } from 'node:crypto';
import { constants } from 'node:fs';
import { copyFile, open, realpath } from 'node:fs/promises';
import { basename, dirname, join, posix } from 'node:path';
import type { Response } from 'express';
import { dataDirectory } from '../../core/config';
import { DatabaseService } from '../../core/database/database.service';
import type { ArtifactsTable, Database } from '../../core/database/schema';
import type { Kysely, Selectable } from 'kysely';
import { sql, type SqlBool } from 'kysely';
import type { PipelineSnapshot, PipelineArtifact } from '../pipelines/pipeline.types';
import type { TaskPayload } from '../tasks/tasks.types';
import type { EnvironmentSetSummary } from '../projects/environment-sets.service';
import { storedDeploymentSelection } from '../deployment-targets/deployment-selection';
import { archiveKey, isLocalImage } from './artifact-availability';
import { requireArtifactDefinition } from './artifact-definitions.service';
import { artifactServiceScope } from './artifact-service-scope';
import {
  ArtifactBuildFilters,
  ArtifactChoiceFilters,
  ArtifactFilters,
} from '../projects/delivery-filters';
import { lockProjectGraph } from '../projects/project-guards';
import { AuditService } from '../audit/audit.service';
import { Roles } from '../auth/auth.decorators';
import type { AuthRequest } from '../auth/auth.guard';
import type { SshTarget } from '../../infrastructure/ssh/ssh.service';
import {
  allowsWorkspaceSnapshotLinks,
  ArtifactPhysicalService,
  isDockerImageReference,
  physicalKey,
  type ArtifactPhysical,
  type WorkspaceDeploymentArchive,
} from './artifact-physical.service';
import { artifactIdentity } from './artifact-identities';
import { graphUnscopedArtifactService } from '../pipelines/delivery-execution-profile';
import { readArtifactSources } from './artifact-sources';
import {
  maxComposeBytes,
  readManagedCompose,
  type ComposeTemplateReference,
} from '../service-configs/compose-template-reference';

export { maxComposeBytes } from '../service-configs/compose-template-reference';

const uuid = '[a-f0-9]{8}(?:-[a-f0-9]{4}){3}-[a-f0-9]{12}';
const sha256 = /^[a-f0-9]{64}$/;

function matchesArtifactText(columns: string[], q: string) {
  const needle = '%' + q.trim().toLowerCase().replace(/[!%_]/g, '!$&') + '%';
  return sql<SqlBool>`(${sql.join(
    columns.map((column) => sql`lower(cast(${sql.ref(column)} as text)) like ${needle} escape '!'`),
    sql` or `,
  )})`;
}

function sourceEvent(value: string | null) {
  if (!value) return undefined;
  const trigger = (JSON.parse(value) as { trigger?: Record<string, unknown> }).trigger;
  if (!trigger?.eventId) return undefined;
  return Object.fromEntries(
    ['eventId', 'repositoryId', 'commitSha', 'ref', 'triggeredAt'].flatMap((key) =>
      typeof trigger[key] === 'string' || typeof trigger[key] === 'number'
        ? [[key, trigger[key]]]
        : [],
    ),
  );
}

function artifactEnvironmentSet(value: string | null) {
  if (!value) return null;
  const set = (JSON.parse(value) as { environmentSet?: EnvironmentSetSummary }).environmentSet;
  return set ? { id: set.id, name: set.name, revision: set.revision } : null;
}

function historicalServerSelection(value: string | null) {
  if (!value) return null;
  const payload = JSON.parse(value) as TaskPayload;
  return payload.targets?.length
    ? {
        serverIds: payload.targets.map((target) => target.id),
        groupIds: [],
        strategy: payload.strategy,
        maxParallel: payload.maxParallel,
        failurePolicy: payload.failurePolicy,
      }
    : null;
}

export function archivedComposeTemplate(
  value: string | null,
  name: string | null,
  checksum: string | null,
  artifactId?: string | null,
): Extract<ComposeTemplateReference, { source: 'ARCHIVE' }> | undefined {
  if (!checksum) return undefined;
  const payload = value ? (JSON.parse(value) as TaskPayload) : undefined;
  const definition = payload?.pipeline?.definition;
  const simplified = payload?.simplifiedAction?.plan;
  const release = simplified?.release;
  const image = simplified?.finish?.images?.find((image) => image.name === name);
  const releaseImage =
    release?.image?.name === name || release?.images?.some((image) => image.name === name);
  const linkedDefinitionId =
    (releaseImage ? release?.composeArtifactDefinitionId : undefined) ??
    image?.composeArtifactDefinitionId;
  const linkedPath =
    artifactId && linkedDefinitionId
      ? simplified?.composeArtifacts?.[linkedDefinitionId]?.relativePath
      : undefined;
  const path =
    definition?.artifacts?.find((declaration) => declaration.name === name)?.composeFilePath ??
    definition?.composeFilePath;
  return {
    source: 'ARCHIVE',
    ...(artifactId && { artifactId }),
    path:
      linkedPath ??
      (path
        ? posix.join(definition?.repoPath ?? '.', path)
        : releaseImage
          ? release?.workspaceComposePath
          : undefined),
    checksum,
  };
}

function declaredImageReference(value: string | null, name: string | null) {
  if (!value || !name) return undefined;
  const payload = JSON.parse(value) as TaskPayload;
  return (
    payload.simplifiedAction?.plan.finish.images?.find(({ name: entry }) => entry === name)
      ?.reference ??
    payload.pipeline?.definition.artifacts?.find((artifact) => artifact.name === name)
      ?.imageReference
  );
}
const digest = /^sha256:[a-f0-9]{64}$/;
const registryReference = /^[a-zA-Z0-9._:/-]+@sha256:[a-f0-9]{64}$/;
const registryTag = /^[a-zA-Z0-9_][a-zA-Z0-9_.-]{0,127}$/;
const imagePlatform = /^[a-z0-9]+\/[a-z0-9]+$/;
const localImageReference = new RegExp(
  `^veyops-build/${uuid}(?:/${uuid})?:[a-f0-9]{40,64}-${uuid}$`,
);
export interface DeploymentArtifact {
  id: string;
  pins?: Record<string, DeploymentArtifact>;
  localArchive?: string;
  checksum?: string;
  imageReference?: string;
  imageId?: string;
  physical?: ArtifactPhysical;
  workspaceArchive?: WorkspaceDeploymentArchive;
  composeYaml?: string;
  composeTemplate?: ComposeTemplateReference;
  offlineImage?: {
    reference: string;
    imageId: string;
    platform: string;
    readArchive: () => Promise<{ localArchive: string; checksum: string }>;
  };
}

type Instance = Selectable<ArtifactsTable>;
type ArchiveRow = Pick<Instance, 'checksum' | 'size_bytes'>;
type FileSelectionRow = Pick<
  Instance,
  'physical_json' | 'storage_type' | 'archive_key' | 'storage_key'
> &
  ArchiveRow;
type LinkedComposeArchive = Pick<
  Instance,
  'compose_artifact_id' | 'compose_checksum' | 'compose_yaml' | 'graph_run_id'
>;
type Verification = {
  status: 'AVAILABLE' | 'MISSING' | 'CHANGED' | 'UNVERIFIABLE';
  reason?: string;
};

export type HistoricalWorkspace = {
  kind: 'HISTORICAL';
  artifactId: string;
  runId: string;
  createdAt: number;
  sizeBytes: number | null;
  serverId?: string;
  sources: { repositoryId: string; ref?: string; commitSha: string; checkoutPath?: string }[];
};

function physicalOf(row: Pick<Instance, 'physical_json'>) {
  return row.physical_json ? (JSON.parse(row.physical_json) as ArtifactPhysical) : undefined;
}

function archivedWorkspace(physical: ArtifactPhysical | undefined, storageType: string) {
  return storageType === 'LOCAL_FILE' &&
    physical?.location === 'BUILDER_PATH' &&
    physical.kind === 'DIRECTORY' &&
    physical.workspace
    ? physical
    : undefined;
}

function reusableWorkspace(row: Instance, status: string | null) {
  if (
    status !== 'SUCCESS' ||
    !row.graph_run_id ||
    row.artifact_type !== 'FILE' ||
    row.artifact_kind !== 'DIRECTORY' ||
    row.lifecycle_state !== 'ACTIVE' ||
    row.pruned_at !== null ||
    row.temporary_root_id !== null
  )
    return undefined;
  const physical = physicalOf(row);
  if (
    physical?.kind !== 'DIRECTORY' ||
    (physical.workspace?.runId !== row.graph_run_id &&
      !(physical.snapshotRunId === row.graph_run_id && allowsWorkspaceSnapshotLinks(physical))) ||
    !physical.sha256 ||
    !sha256.test(physical.sha256) ||
    !Number.isSafeInteger(physical.sizeBytes) ||
    physical.sizeBytes! < 0
  )
    return undefined;
  return row.storage_type === 'REMOTE_FILE' &&
    physical.location === 'SERVER_PATH' &&
    physical.serverId &&
    physical.serverId === row.server_id
    ? physical
    : archivedWorkspace(physical, row.storage_type);
}

function applicationServer(row: Pick<Instance, 'physical_json' | 'server_id'>) {
  return physicalOf(row)?.location === 'REGISTRY' ? null : row.server_id;
}
function displayPhysical(row: Pick<Instance, 'physical_json'>) {
  const real = physicalOf(row);
  if (!real) return undefined;
  const display = { ...real };
  delete display.ownerToken;
  delete display.hostKeyFingerprint;
  return display;
}

function hasDeployableMetadata(row: Selectable<ArtifactsTable>, managedCompose: boolean) {
  if (row.lifecycle_state !== 'ACTIVE') return false;
  if (row.pruned_at !== null && row.storage_type !== 'REGISTRY_IMAGE') return false;
  const hasArchive = Boolean(
    archiveKey(row) &&
    row.checksum &&
    sha256.test(row.checksum) &&
    row.size_bytes !== null &&
    Number.isSafeInteger(row.size_bytes) &&
    row.size_bytes > 0,
  );
  const physical = physicalOf(row);
  if (row.artifact_type === 'FILE')
    return (
      physical?.location === 'SERVER_PATH' || (hasArchive && row.storage_type === 'LOCAL_FILE')
    );
  if (
    row.artifact_type !== 'DOCKER_IMAGE' ||
    (!managedCompose &&
      (!row.compose_yaml ||
        Buffer.byteLength(row.compose_yaml) > maxComposeBytes ||
        !row.compose_checksum ||
        !sha256.test(row.compose_checksum))) ||
    !row.image_digest ||
    !digest.test(row.image_digest)
  )
    return false;
  if (row.storage_type === 'REGISTRY_IMAGE')
    return (
      registryReference.test(row.storage_key) && row.storage_key.endsWith(`@${row.image_digest}`)
    );
  if (
    row.storage_type === 'LOCAL_IMAGE' &&
    hasArchive &&
    row.graph_run_id &&
    row.storage_key.endsWith(`:run-${row.graph_run_id}`) &&
    isDockerImageReference(row.storage_key)
  )
    return true;
  if (
    row.storage_type === 'REMOTE_IMAGE' &&
    physical?.kind === 'DOCKER_IMAGE' &&
    physical.location === 'DOCKER_ENGINE' &&
    physical.owner === 'EXTERNAL'
  )
    return (
      row.graph_run_id !== null &&
      row.server_id !== null &&
      physical.serverId === row.server_id &&
      Boolean(physical.engineId && physical.hostKeyFingerprint && physical.platform) &&
      physical.imageId === row.image_digest &&
      physical.imageReference === row.storage_key &&
      isDockerImageReference(row.storage_key)
    );
  return (
    (hasArchive || (physical?.location === 'DOCKER_ENGINE' && !!row.server_id)) &&
    isLocalImage(row.storage_type) &&
    localImageReference.test(row.storage_key)
  );
}

function checksumOf(text: string) {
  return createHash('sha256').update(text).digest('hex');
}

export function replicaContent(row: Pick<Instance, 'physical_json' | 'artifact_kind'>) {
  const physical = row.physical_json && (JSON.parse(row.physical_json) as ArtifactPhysical);
  if (!physical || physical.kind !== row.artifact_kind) return undefined;
  if (physical.kind === 'DOCKER_IMAGE')
    return physical.imageId && physical.platform && physical.imageReference
      ? JSON.stringify([
          physical.kind,
          physical.imageId,
          physical.platform,
          physical.imageReference,
        ])
      : undefined;
  return physical.sha256 && physical.sizeBytes !== undefined
    ? JSON.stringify([physical.kind, physical.sha256, physical.sizeBytes, physical.fileName])
    : undefined;
}

export function deploymentFingerprint(row: Selectable<ArtifactsTable>) {
  return checksumOf(
    JSON.stringify([
      row.id,
      row.pipeline_run_id,
      row.server_id,
      row.source_commit,
      row.artifact_name,
      row.artifact_kind,
      row.graph_run_id,
      row.graph_node_run_id,
      row.artifact_type,
      row.storage_type,
      row.storage_key,
      row.archive_key,
      row.checksum,
      row.size_bytes,
      row.image_digest,
      row.archive_image_id,
      row.archive_image_platform,
      row.compose_checksum,
      row.physical_json,
      ...(row.artifact_definition_id ? [row.artifact_definition_id] : []),
      ...(row.compose_artifact_id ? [row.compose_artifact_id] : []),
    ]),
  );
}

@Injectable()
export class ArtifactsService {
  constructor(
    private readonly database: DatabaseService,
    @Optional() private readonly physical?: ArtifactPhysicalService,
    @Optional() private readonly audit?: AuditService,
    @Optional() private readonly images?: ImageInventoryService,
    @Optional() private readonly servers?: ServersService,
  ) {}

  async assertArchivedComposeScope(
    db: Kysely<Database>,
    projectId: string,
    serviceId: string,
    image: LinkedComposeArchive,
  ) {
    if (!image.compose_artifact_id) return;
    if (
      !image.graph_run_id ||
      !image.compose_yaml ||
      checksumOf(image.compose_yaml) !== image.compose_checksum
    )
      throw new ConflictException('镜像关联的 Compose 归档不完整或校验失败');
    // The image stores verified bytes. The original file record proves the origin
    // and current service scope even after the remote file is cleaned up.
    const file = await db
      .selectFrom('artifacts')
      .select('id')
      .where('id', '=', image.compose_artifact_id)
      .where('project_id', '=', projectId)
      .where('graph_run_id', '=', image.graph_run_id)
      .where('artifact_type', '=', 'FILE')
      .where('artifact_kind', '=', 'FILE')
      .where('temporary_root_id', 'is', null)
      .where('artifact_definition_id', 'is not', null)
      .where('checksum', '=', image.compose_checksum)
      .where('size_bytes', '=', Buffer.byteLength(image.compose_yaml))
      .where(artifactServiceScope('artifacts', serviceId))
      .executeTakeFirst();
    if (!file)
      throw new ConflictException('Compose 文件版本与镜像来源不一致，或该文件未关联当前服务');
  }

  async create(
    snapshot: PipelineSnapshot,
    artifact: Omit<PipelineArtifact, 'id'>,
    flowItemId?: string,
    guard?: (tx: import('kysely').Transaction<Database>) => Promise<void>,
  ) {
    const grouped = snapshot.graph
      ? artifactIdentity(snapshot, artifact.name, artifact.serverId, flowItemId)
      : undefined;
    const id = grouped?.instanceId ?? randomUUID();
    const temporaryRootId =
      artifact.persist === false ? (snapshot.graph?.rootRunId ?? snapshot.graph?.runId) : undefined;
    if (artifact.persist === false && !temporaryRootId)
      throw new BadRequestException('临时产物只能在执行图运行中登记');
    const d = snapshot.definition;
    const artifactType = artifact.kind
      ? artifact.kind === 'DOCKER_IMAGE'
        ? 'DOCKER_IMAGE'
        : 'FILE'
      : d.artifactType;
    const storageType =
      artifact.storageType ??
      (artifactType === 'DOCKER_IMAGE'
        ? 'REGISTRY_IMAGE'
        : artifact.serverId
          ? 'REMOTE_FILE'
          : 'LOCAL_FILE');
    const localImage = isLocalImage(storageType);
    const imageTagPosition = artifact.imageReference?.lastIndexOf(':') ?? -1;
    const declared = d.artifacts?.find((entry) => entry.name === artifact.name);
    const sources =
      artifactType === 'DOCKER_IMAGE' && declared?.imageReference
        ? []
        : (artifact.sources ?? snapshot.artifactSources);
    const recipe =
      artifact.rebuildRecipe ??
      (artifact.buildInputs ? recipeFromBuild(snapshot, artifact.buildInputs) : undefined);
    const physicalJson = artifact.physical ? JSON.stringify(artifact.physical) : null;
    const locationKey = artifact.physical ? physicalKey(artifact.physical) : null;
    const composeChecksum = artifact.composeYaml ? checksumOf(artifact.composeYaml) : null;
    await this.database.db.transaction().execute(async (tx) => {
      if (guard) await guard(tx);
      if (grouped || locationKey || artifact.artifactDefinitionId || artifact.composeArtifactId)
        await lockProjectGraph(tx);
      if (artifact.artifactDefinitionId) {
        const definition = await requireArtifactDefinition(
          tx,
          snapshot.projectId,
          artifact.artifactDefinitionId,
        );
        if (definition.kind !== artifact.kind || definition.slug !== artifact.name)
          throw new ConflictException('登记的产物类型或标识与项目产物定义不一致');
      }
      if (artifact.composeArtifactId) {
        if (artifactType !== 'DOCKER_IMAGE' || !snapshot.graph || !artifact.composeYaml)
          throw new BadRequestException('Compose 文件版本只能与同次运行的镜像一起登记');
        const file = await tx
          .selectFrom('artifacts')
          .select(['checksum', 'size_bytes'])
          .where('id', '=', artifact.composeArtifactId)
          .where('project_id', '=', snapshot.projectId)
          .where('graph_run_id', '=', snapshot.graph.runId)
          .where('artifact_type', '=', 'FILE')
          .where('artifact_kind', '=', 'FILE')
          .where('artifact_definition_id', 'is not', null)
          .where('lifecycle_state', '=', 'ACTIVE')
          .where('pruned_at', 'is', null)
          .where('temporary_root_id', 'is', null)
          .where('verification_status', '=', 'AVAILABLE')
          .executeTakeFirst();
        if (
          !file ||
          file.checksum !== composeChecksum ||
          file.size_bytes !== Buffer.byteLength(artifact.composeYaml)
        )
          throw new ConflictException('Compose 归档与本次登记的文件版本不一致');
      }
      if (
        temporaryRootId &&
        !(await tx
          .selectFrom('execution_flow_runs')
          .select('id')
          .where('id', '=', temporaryRootId)
          .where('project_id', '=', snapshot.projectId)
          .where('status', 'in', ['QUEUED', 'RUNNING', 'WAITING'])
          .executeTakeFirst())
      )
        throw new ConflictException('临时产物的根运行已结束');
      if (
        locationKey &&
        (await tx
          .selectFrom('artifacts')
          .select('id')
          .where('physical_key', '=', locationKey)
          .where('lifecycle_state', '=', 'CLEANING')
          .executeTakeFirst())
      )
        throw new ConflictException('产物实物正在清理，请稍后恢复登记');
      if (grouped) {
        const previous = await tx
          .selectFrom('artifacts')
          .select([
            'project_id',
            'artifact_definition_id',
            'pipeline_run_id',
            'physical_json',
            'compose_checksum',
            'compose_artifact_id',
            'source_commit',
            'lifecycle_state',
          ])
          .where('id', '=', id)
          .executeTakeFirst();
        if (previous) {
          if (
            previous.project_id !== snapshot.projectId ||
            previous.artifact_definition_id !== (artifact.artifactDefinitionId ?? null) ||
            previous.pipeline_run_id !== snapshot.runId ||
            previous.physical_json !== physicalJson ||
            previous.source_commit !== snapshot.commitSha ||
            previous.lifecycle_state !== 'ACTIVE'
          )
            throw new ConflictException('已登记的产物与本次恢复的实物不一致');
          if (
            previous.compose_checksum !== composeChecksum ||
            previous.compose_artifact_id !== (artifact.composeArtifactId ?? null)
          )
            throw new ConflictException(
              '已登记的产物「' + artifact.name + '」的 Compose 归档与本次恢复不一致',
            );
          return;
        }
      }
      const origin = snapshot.graph
        ? await tx
            .selectFrom('execution_flow_runs')
            .select('inputs_json')
            .where('id', '=', snapshot.graph.runId)
            .executeTakeFirst()
        : undefined;
      await tx
        .insertInto('artifacts')
        .values({
          id,
          logical_artifact_id: grouped?.artifactId ?? id,
          physical_json: physicalJson,
          physical_key: locationKey,
          temporary_root_id: temporaryRootId ?? null,
          environment_set_id: artifactEnvironmentSet(origin?.inputs_json ?? null)?.id ?? null,
          verification_status:
            artifact.physical || (localImage && artifact.archiveKey) ? 'AVAILABLE' : null,
          verified_at: artifact.physical || (localImage && artifact.archiveKey) ? Date.now() : null,
          project_id: snapshot.projectId,
          service_id: snapshot.serviceId,
          artifact_definition_id: artifact.artifactDefinitionId ?? null,
          pipeline_run_id: snapshot.runId,
          artifact_type: artifactType,
          artifact_name: artifact.name ?? null,
          artifact_kind: artifact.kind ?? null,
          graph_run_id: snapshot.graph?.runId ?? null,
          graph_node_run_id: snapshot.graph?.nodeRunId ?? null,
          storage_type: storageType,
          storage_key: artifact.storageKey,
          archive_key: artifact.archiveKey ?? null,
          image_build_recipe: recipe ? JSON.stringify(recipe) : null,
          rebuilt_from_artifact_id: artifact.rebuildParent?.artifactId ?? null,
          rebuilt_from_image_id: artifact.rebuildParent?.imageId ?? null,
          rebuilt_from_server_id: artifact.rebuildParent?.serverId ?? null,
          built_image_id:
            artifact.builtImageId ?? artifact.imageId ?? artifact.physical?.imageId ?? null,
          built_image_platform:
            artifact.builtImagePlatform ??
            artifact.physical?.platform ??
            artifact.archiveImagePlatform ??
            null,
          archive_image_id: artifact.archiveImageId ?? null,
          archive_image_platform: artifact.archiveImagePlatform ?? null,
          server_id: artifact.serverId ?? null,
          registry_id:
            storageType === 'REGISTRY_IMAGE'
              ? (d.registryId ?? null)
              : (artifact.physical?.publishedImage?.registryId ?? null),
          image_repository: localImage
            ? artifact.imageReference!.slice(0, imageTagPosition)
            : (artifact.imageReference?.split('@')[0] ?? d.imageRepository ?? null),
          image_tag: localImage
            ? artifact.imageReference!.slice(imageTagPosition + 1)
            : (artifact.imageTag ?? null),
          image_digest: artifact.imageId ?? artifact.imageDigest ?? null,
          compose_yaml: artifact.composeYaml ?? null,
          compose_checksum: composeChecksum,
          compose_artifact_id: artifact.composeArtifactId ?? null,
          checksum: artifact.checksum ?? null,
          size_bytes: artifact.sizeBytes ?? null,
          source_commit: snapshot.commitSha,
          source_manifest: sources ? 1 : null,
          created_at: Date.now(),
        })
        .execute();
      if (sources?.length)
        await tx
          .insertInto('artifact_sources')
          .values(
            sources.map((source, position) => ({
              artifact_id: id,
              position,
              repository_id: source.repositoryId,
              commit_sha: source.commitSha,
              git_ref: source.ref ?? null,
              commit_subject: source.subject ?? null,
              workspace_run_id: source.workspace?.runId ?? null,
              workspace_node_run_id: source.workspace?.nodeRunId ?? null,
              path: source.path ?? null,
            })),
          )
          .execute();
      if (grouped && this.audit)
        await this.audit.record(
          null,
          'artifact.register',
          'artifact',
          id,
          {
            projectId: snapshot.projectId,
            artifactId: grouped.artifactId,
            serverId: artifact.serverId,
            temporary: Boolean(temporaryRootId),
          },
          tx,
        );
    });
    if (artifactType === 'DOCKER_IMAGE' && artifact.serverId && this.images)
      await this.images.afterRegistration(artifact.serverId).catch(() => undefined);
    return { ...artifact, id };
  }
  async list(
    projectId?: string,
    pipelineRunId?: string,
    filters: ArtifactFilters = {},
    includeTemporary = false,
    purpose?: ArtifactChoiceFilters['purpose'],
  ) {
    let query = this.database.db
      .selectFrom('artifacts')
      .leftJoin('project_artifact_definitions as definition', (join) =>
        join
          .onRef('definition.id', '=', 'artifacts.artifact_definition_id')
          .onRef('definition.project_id', '=', 'artifacts.project_id'),
      )
      .leftJoin('pipeline_runs', 'pipeline_runs.id', 'artifacts.pipeline_run_id')
      .leftJoin('pipeline_versions', 'pipeline_versions.id', 'pipeline_runs.pipeline_version_id')
      .leftJoin('tasks', 'tasks.id', 'pipeline_runs.task_id')
      .leftJoin('execution_flow_runs as flow', (join) =>
        join
          .onRef('flow.id', '=', 'artifacts.graph_run_id')
          .onRef('flow.project_id', '=', 'artifacts.project_id'),
      )
      .leftJoin('execution_node_runs as node', (join) =>
        join
          .onRef('node.id', '=', 'artifacts.graph_node_run_id')
          .onRef('node.run_id', '=', 'flow.id'),
      )
      .selectAll('artifacts')
      .select([
        'definition.name as artifactDisplayName',
        'definition.slug as artifactSlug',
        'pipeline_runs.pipeline_id as pipelineId',
        'pipeline_runs.task_id as taskId',
        'pipeline_versions.version as pipelineVersion',
        'pipeline_runs.environment_id as environmentId',
        'pipeline_runs.target_id as targetId',
        'pipeline_runs.target_selection_json as targetSelectionJson',
        'tasks.payload_json as sourceTaskPayload',
        'tasks.status as taskStatus',
        'flow.version as graphVersion',
        'flow.flow_name as graphFlowName',
        'flow.inputs_json as graphInputs',
        'flow.status as workspaceRunStatus',
        'node.name as graphNodeName',
        'node.node_type as graphNodeType',
        'node.node_id as graphNodeId',
      ])
      .select((eb) =>
        eb
          .selectFrom('service_compose_templates as template')
          .select('template.checksum')
          .whereRef('template.service_id', '=', 'artifacts.service_id')
          .whereRef('template.environment_id', '=', 'pipeline_runs.environment_id')
          .orderBy('template.version', 'desc')
          .limit(1)
          .as('managedComposeChecksum'),
      );
    if (projectId) query = query.where('artifacts.project_id', '=', projectId);
    if (!includeTemporary) query = query.where('artifacts.temporary_root_id', 'is', null);
    if (purpose) {
      query = query
        .where('artifacts.lifecycle_state', '=', 'ACTIVE')
        .where('artifacts.pruned_at', 'is', null)
        .where((eb) =>
          eb.or([
            eb('artifacts.verification_status', 'is', null),
            eb('artifacts.verification_status', 'in', ['NOT_CHECKED', 'AVAILABLE']),
          ]),
        );
      if (purpose === 'NAMED')
        query = query
          .where('artifacts.artifact_definition_id', 'is not', null)
          .where('artifacts.physical_json', 'is not', null)
          .where('artifacts.archive_deleted_at', 'is', null);
      if (purpose === 'WORKSPACE')
        query = query
          .where('flow.status', '=', 'SUCCESS')
          .where('artifacts.artifact_kind', '=', 'DIRECTORY');
      if (purpose === 'DEPLOY')
        query = query.where('tasks.status', 'in', ['SUCCESS', 'PARTIAL_FAILED']);
    }
    if (pipelineRunId) query = query.where('artifacts.pipeline_run_id', '=', pipelineRunId);
    if (filters.graphRunId) query = query.where('artifacts.graph_run_id', '=', filters.graphRunId);
    if (filters.q?.trim())
      query = query.where(
        matchesArtifactText(
          [
            'artifacts.id',
            'artifacts.logical_artifact_id',
            'artifacts.graph_run_id',
            'artifacts.pipeline_run_id',
            'flow.flow_name',
            'artifacts.source_commit',
            'artifacts.image_tag',
            'artifacts.image_digest',
          ],
          filters.q,
        ),
      );
    if (filters.taskId) query = query.where('pipeline_runs.task_id', '=', filters.taskId);
    if (filters.recordId)
      query = query.where((eb) =>
        eb.or([
          eb('artifacts.id', '=', filters.recordId!),
          eb('artifacts.logical_artifact_id', '=', filters.recordId!),
        ]),
      );
    if (filters.serviceId)
      query = query.where(artifactServiceScope('artifacts', filters.serviceId));
    if (filters.artifactDefinitionId)
      query = query.where('artifacts.artifact_definition_id', '=', filters.artifactDefinitionId);
    if (filters.unclassified) query = query.where('artifacts.artifact_definition_id', 'is', null);
    if (filters.environmentId)
      query = query.where('pipeline_runs.environment_id', '=', filters.environmentId);
    if (filters.environmentSetId)
      query = query.where('artifacts.environment_set_id', '=', filters.environmentSetId);
    if (filters.serverId) query = query.where('artifacts.server_id', '=', filters.serverId);
    if (filters.kind)
      query = query.where(
        (eb) => eb.fn.coalesce('artifacts.artifact_kind', 'artifacts.artifact_type'),
        '=',
        filters.kind,
      );
    if (filters.verificationStatus)
      query = query.where(
        (eb) => eb.fn.coalesce('artifacts.verification_status', eb.val('NOT_CHECKED')),
        '=',
        filters.verificationStatus!,
      );
    if (filters.commit || filters.commitSha || filters.repositoryId || filters.ref) {
      const sha = (filters.commitSha ?? filters.commit)?.toLowerCase();
      query = query.where((eb) => {
        const matched = eb.exists(
          eb
            .selectFrom('artifact_sources as source')
            .select('source.artifact_id')
            .whereRef('source.artifact_id', '=', 'artifacts.id')
            .$if(Boolean(filters.repositoryId), (q) =>
              q.where('source.repository_id', '=', filters.repositoryId!),
            )
            .$if(Boolean(filters.ref), (q) => q.where('source.git_ref', '=', filters.ref!))
            .$if(Boolean(sha), (q) => q.where('source.commit_sha', 'like', sha + '%')),
        );
        return !filters.repositoryId && !filters.ref && sha
          ? eb.or([
              matched,
              eb.and([
                eb('artifacts.source_manifest', 'is', null),
                eb('artifacts.source_commit', 'like', sha + '%'),
              ]),
            ])
          : matched;
      });
    }
    if (filters.cursor) {
      const cursor = await this.database.db
        .selectFrom('artifacts')
        .select(['id', 'created_at'])
        .where('id', '=', filters.cursor)
        .executeTakeFirst();
      if (!cursor) throw new BadRequestException('无效的产物分页位置');
      query = query.where((eb) =>
        eb.or([
          eb('artifacts.created_at', '<', cursor.created_at),
          eb.and([
            eb('artifacts.created_at', '=', cursor.created_at),
            eb('artifacts.id', '<', cursor.id),
          ]),
        ]),
      );
    }
    const rows = await query
      .orderBy('artifacts.created_at', 'desc')
      .orderBy('artifacts.id', 'desc')
      .limit(filters.limit ?? 200)
      .execute();
    const sources = await readArtifactSources(
      this.database.db,
      rows.map(({ id }) => id),
    );
    return rows.map((r) => ({
      id: r.id,
      artifactId: r.logical_artifact_id ?? r.id,
      artifactDefinitionId: r.artifact_definition_id,
      instanceId: r.id,
      physical: displayPhysical(r),
      lifecycleState: r.lifecycle_state,
      verificationStatus: r.verification_status ?? 'NOT_CHECKED',
      verificationReason: r.verification_reason,
      verifiedAt: r.verified_at,
      temporary: Boolean(r.temporary_root_id),
      workspaceReusable:
        !['MISSING', 'CHANGED', 'UNVERIFIABLE'].includes(r.verification_status ?? '') &&
        Boolean(reusableWorkspace(r, r.workspaceRunStatus)),
      namedInputAvailable: Boolean(
        r.artifact_definition_id &&
        r.physical_json &&
        r.lifecycle_state === 'ACTIVE' &&
        r.pruned_at === null &&
        r.archive_deleted_at === null &&
        r.temporary_root_id === null &&
        ['NOT_CHECKED', 'AVAILABLE'].includes(r.verification_status ?? 'NOT_CHECKED'),
      ),
      projectId: r.project_id,
      serviceId:
        r.service_id === graphUnscopedArtifactService(r.project_id).id ? null : r.service_id,
      pipelineRunId: r.pipeline_run_id,
      taskId: r.taskId,
      pipelineId: r.pipelineId,
      pipelineVersion: r.pipelineVersion,
      environmentId: r.environmentId,
      targetId: r.targetId,
      targetSelection:
        historicalServerSelection(r.sourceTaskPayload) ??
        storedDeploymentSelection(r.targetSelectionJson),
      deployable:
        (r.taskStatus === 'SUCCESS' || r.taskStatus === 'PARTIAL_FAILED') &&
        (Boolean(r.artifact_definition_id) ||
          r.service_id !== graphUnscopedArtifactService(r.project_id).id) &&
        hasDeployableMetadata(r, Boolean(r.managedComposeChecksum)),
      artifactType: r.artifact_type,
      name: r.artifact_name,
      displayName: r.artifactDisplayName,
      slug: r.artifactSlug,
      kind: r.artifact_kind ?? r.artifact_type,
      graphRunId: r.graph_run_id,
      graphNodeRunId: r.graph_node_run_id,
      graphNodeId: r.graphNodeId,
      graphVersion: r.graphVersion,
      graphFlowName: r.graphFlowName,
      graphNodeName: r.graphNodeName,
      storageType: r.storage_type,
      storageKey: r.storage_key,
      downloadAvailable: r.pruned_at === null && Boolean(archiveKey(r)),
      pinnedAt: r.pinned_at,
      prunedAt: r.pruned_at,
      archiveDeletedAt: r.archive_deleted_at,
      archiveImageId: r.archive_image_id,
      archiveImagePlatform: r.archive_image_platform,
      serverId: r.server_id,
      publishedImage: physicalOf(r)?.publishedImage,
      imageRepository: r.image_repository,
      imageTag: r.image_tag,
      imageDigest: isLocalImage(r.storage_type) ? null : r.image_digest,
      imageId: r.built_image_id ?? (isLocalImage(r.storage_type) ? r.image_digest : null),
      rebuiltFromArtifactId: r.rebuilt_from_artifact_id,
      rebuiltFromImageId: r.rebuilt_from_image_id,
      imagePlatform: r.built_image_platform ?? r.archive_image_platform ?? physicalOf(r)?.platform,
      checksum: r.checksum,
      sizeBytes: r.size_bytes,
      sourceCommit: r.source_commit,
      sources: sources.get(r.id),
      sourceEvent: sourceEvent(r.graphInputs),
      environmentSet: artifactEnvironmentSet(r.graphInputs),
      composeTemplate: archivedComposeTemplate(
        r.sourceTaskPayload,
        r.artifact_name,
        r.compose_checksum,
        r.compose_artifact_id,
      ),
      imageOrigin:
        r.artifact_type === 'DOCKER_IMAGE'
          ? r.graphNodeType === 'REGISTER_ARTIFACT' ||
            declaredImageReference(r.sourceTaskPayload, r.artifact_name)
            ? 'REGISTERED_IMAGE'
            : sources.get(r.id)?.length
              ? 'BUILD'
              : undefined
          : undefined,
      sourceImageReference:
        r.artifact_type === 'DOCKER_IMAGE'
          ? declaredImageReference(r.sourceTaskPayload, r.artifact_name)
          : undefined,
      createdAt: r.created_at,
    }));
  }

  async choices(filters: ArtifactChoiceFilters) {
    if (!filters.projectId) throw new BadRequestException('请选择项目');
    const limit = filters.limit ?? 30;
    const items: Awaited<ReturnType<typeof this.list>> = [];
    let cursor = filters.cursor;
    // Some legacy physical identities require parsing before deciding eligibility.
    // Scan past rejected records so a page with no valid rows cannot hide older versions.
    for (;;) {
      const rows = await this.list(
        filters.projectId,
        filters.pipelineRunId,
        {
          ...filters,
          cursor,
          limit: 200,
        },
        false,
        filters.purpose,
      );
      for (const item of rows) {
        const usable =
          filters.purpose === 'WORKSPACE'
            ? item.workspaceReusable
            : filters.purpose === 'NAMED'
              ? item.namedInputAvailable
              : item.deployable &&
                item.prunedAt === null &&
                ['AVAILABLE', 'NOT_CHECKED'].includes(item.verificationStatus);
        if (!usable) continue;
        if (items.length === limit) return { items, nextCursor: items[limit - 1]!.id };
        items.push(item);
      }
      if (rows.length < 200) return { items, nextCursor: null };
      cursor = rows[rows.length - 1]!.id;
    }
  }

  async builds(filters: ArtifactFilters, definitionIds: string[]) {
    if (!filters.projectId || !definitionIds.length)
      throw new BadRequestException('请选择项目和产物定义');
    const limit = filters.limit ?? 30;
    let query = this.database.db
      .selectFrom('execution_flow_runs as flow')
      .select(['flow.id', 'flow.flow_name as name', 'flow.created_at as createdAt'])
      .where('flow.project_id', '=', filters.projectId)
      .where('flow.deleted_at', 'is', null)
      .where((eb) =>
        eb.exists(
          eb
            .selectFrom('artifacts')
            .select('artifacts.id')
            .whereRef('artifacts.graph_run_id', '=', 'flow.id')
            .whereRef('artifacts.project_id', '=', 'flow.project_id')
            .where('artifacts.temporary_root_id', 'is', null)
            .where('artifacts.artifact_definition_id', 'in', definitionIds)
            .$if(Boolean(filters.serviceId), (q) =>
              q.where(artifactServiceScope('artifacts', filters.serviceId!)),
            ),
        ),
      );
    if (filters.q?.trim())
      query = query.where(matchesArtifactText(['flow.id', 'flow.flow_name'], filters.q));
    if (filters.cursor) {
      const last = await this.database.db
        .selectFrom('execution_flow_runs')
        .select(['id', 'created_at'])
        .where('project_id', '=', filters.projectId)
        .where('id', '=', filters.cursor)
        .executeTakeFirst();
      if (!last) throw new BadRequestException('构建分页位置已失效');
      query = query.where((eb) =>
        eb.or([
          eb('flow.created_at', '<', last.created_at),
          eb.and([eb('flow.created_at', '=', last.created_at), eb('flow.id', '<', last.id)]),
        ]),
      );
    }
    const found = await query
      .orderBy('flow.created_at', 'desc')
      .orderBy('flow.id', 'desc')
      .limit(limit + 1)
      .execute();
    return {
      items: found.slice(0, limit),
      nextCursor: found.length > limit ? found[limit - 1]!.id : null,
    };
  }

  async detail(id: string) {
    const row = await this.database.db
      .selectFrom('artifacts')
      .select(['project_id', 'logical_artifact_id', 'id'])
      .where((eb) => eb.or([eb('id', '=', id), eb('logical_artifact_id', '=', id)]))
      .executeTakeFirst();
    if (!row) throw new NotFoundException('产物不存在');
    const artifactId = row.logical_artifact_id ?? row.id;
    return {
      artifactId,
      instances: await this.list(row.project_id, undefined, { recordId: artifactId }, true),
    };
  }
  async buildVersions(filters: ArtifactBuildFilters, runId: string) {
    if (!filters.projectId) throw new BadRequestException('请选择项目');
    const run = await this.database.db
      .selectFrom('execution_flow_runs')
      .select('id')
      .where('project_id', '=', filters.projectId)
      .where('id', '=', runId)
      .where('deleted_at', 'is', null)
      .executeTakeFirst();
    if (!run) throw new NotFoundException('来源构建不存在');
    const rows = await this.database.db
      .selectFrom('artifacts')
      .select([
        'id',
        'artifact_definition_id',
        'logical_artifact_id',
        'physical_json',
        'artifact_kind',
      ])
      .where('project_id', '=', filters.projectId)
      .where('graph_run_id', '=', runId)
      .where('artifact_definition_id', 'in', filters.definitions)
      .where('temporary_root_id', 'is', null)
      .where('pruned_at', 'is', null)
      .where('archive_deleted_at', 'is', null)
      .where('lifecycle_state', '=', 'ACTIVE')
      .where('physical_json', 'is not', null)
      .where((eb) =>
        eb.or([
          eb('verification_status', 'is', null),
          eb('verification_status', 'in', ['AVAILABLE', 'NOT_CHECKED']),
        ]),
      )
      .$if(Boolean(filters.serviceId), (q) =>
        q.where(artifactServiceScope('artifacts', filters.serviceId!)),
      )
      .orderBy('created_at', 'desc')
      .orderBy('id', 'desc')
      .execute();
    return filters.definitions.map((definitionId) => {
      const items = rows.filter((r) => r.artifact_definition_id === definitionId);
      const first = items[0];
      if (!first) return { definitionId, reason: 'MISSING' };
      if (items.length > 1) {
        const identity = replicaContent(first);
        if (
          !identity ||
          items.some(
            (r) =>
              !first.logical_artifact_id ||
              r.logical_artifact_id !== first.logical_artifact_id ||
              replicaContent(r) !== identity,
          )
        )
          return { definitionId, reason: 'AMBIGUOUS' };
      }
      return { definitionId, instanceId: first.id };
    });
  }

  async checkSelection(projectId: string, instanceId: string, targetIds: string[]) {
    const row = await this.database.db
      .selectFrom('artifacts')
      .selectAll()
      .where('project_id', '=', projectId)
      .where('id', '=', instanceId)
      .where('temporary_root_id', 'is', null)
      .where('lifecycle_state', '=', 'ACTIVE')
      .executeTakeFirst();
    if (!row || row.pruned_at !== null || row.archive_deleted_at !== null)
      return { status: 'MISSING', reason: '该版本已清理或已移除' };
    const targets: SshTarget[] = [];
    for (const id of targetIds) {
      const target = await this.servers?.get(id).catch((err: unknown) => {
        if (!(err instanceof NotFoundException)) throw err;
        return undefined;
      });
      if (!target?.hostKeyFingerprint || !target.credentialId)
        return { status: 'UNVERIFIABLE', reason: '执行目标不可用 · ' + (target?.name ?? id) };
      targets.push(target);
    }
    const source = await this.check(row);
    const physical = physicalOf(row);
    if (source.status === 'AVAILABLE' || physical?.kind !== 'DOCKER_IMAGE' || !targets.length)
      return source;
    for (const target of targets) {
      if (!(await this.physical?.verifyCachedFlowImage(physical, target))) return source;
    }
    return { status: 'AVAILABLE' };
  }

  async checkInstances(id: string, instanceIds: string[] | undefined, userId: string) {
    const { artifactId, instances } = await this.detail(id);
    const chosen = instances.filter(
      (entry) => !instanceIds?.length || instanceIds.includes(entry.id),
    );
    if (instanceIds?.length && chosen.length !== instanceIds.length)
      throw new BadRequestException('部分实物实例不属于该产物');
    for (const instance of chosen) {
      const row = await this.database.db
        .selectFrom('artifacts')
        .selectAll()
        .where('id', '=', instance.id)
        .where('lifecycle_state', '=', 'ACTIVE')
        .executeTakeFirst();
      if (!row) continue;
      const check = await this.check(row, undefined, 'imageId');
      await this.recordCheck(row, check, userId);
      await this.audit?.record(userId, 'artifact.verify', 'artifact', instance.id, {
        artifactId,
        status: check.status,
      });
    }
    return this.detail(artifactId);
  }

  private async check(
    row: Instance,
    target?: SshTarget,
    imageLookup: 'reference' | 'imageId' = 'reference',
  ): Promise<Verification> {
    const physical = physicalOf(row);
    if (physical && !archivedWorkspace(physical, row.storage_type))
      return this.physical
        ? physical.publishedImage
          ? this.physical.verifyFlowImage(physical, target, undefined, imageLookup)
          : this.physical.verify(physical, target, undefined, imageLookup)
        : {
            status: 'UNVERIFIABLE',
            reason: '产物实物验证服务不可用',
          };
    const key = archiveKey(row);
    if (!key) return { status: 'UNVERIFIABLE', reason: '缺少可验证的实物描述' };
    try {
      await this.verifiedArchive(key, row);
      return { status: 'AVAILABLE' };
    } catch (error) {
      if (error instanceof NotFoundException) return { status: 'MISSING', reason: error.message };
      if (error instanceof ConflictException) return { status: 'CHANGED', reason: error.message };
      return { status: 'UNVERIFIABLE', reason: '产物归档无法读取' };
    }
  }

  async requireFlowInstance(id: string, runId: string) {
    const instance = await this.database.db
      .selectFrom('artifacts')
      .selectAll()
      .where('id', '=', id)
      .where('graph_run_id', '=', runId)
      .where('lifecycle_state', '=', 'ACTIVE')
      .executeTakeFirst();
    if (!instance) return false;
    const verification = await this.check(instance);
    if (verification.status !== 'AVAILABLE')
      throw new ConflictException(verification.reason ?? '已登记的镜像实例不可用');
    return true;
  }

  async checkFlowInput(row: Instance, target: SshTarget) {
    const check = await this.check(row);
    await this.recordCheck(row, check);
    if (check.status !== 'AVAILABLE' && row.artifact_kind === 'DOCKER_IMAGE') {
      const physical = physicalOf(row);
      if (physical && (await this.physical?.verifyCachedFlowImage(physical, target)))
        return { status: 'AVAILABLE' as const };
    }
    return check;
  }

  private async historicalWorkspaceRow(db: Kysely<Database>, projectId: string, id: string) {
    const row = await db
      .selectFrom('artifacts')
      .innerJoin('execution_flow_runs as flow', (join) =>
        join
          .onRef('flow.id', '=', 'artifacts.graph_run_id')
          .onRef('flow.project_id', '=', 'artifacts.project_id'),
      )
      .selectAll('artifacts')
      .select('flow.status as workspaceRunStatus')
      .where('artifacts.id', '=', id)
      .where('artifacts.project_id', '=', projectId)
      .executeTakeFirst();
    const physical = row && reusableWorkspace(row, row.workspaceRunStatus);
    if (!row || !physical)
      throw new ConflictException(
        '所选产物不是当前项目中可用的持久执行目录，可能已清理或来源运行未成功',
      );
    return { row, physical, fingerprint: deploymentFingerprint(row) };
  }

  async planHistoricalWorkspace(projectId: string, id: string) {
    const { row, fingerprint } = await this.historicalWorkspaceRow(this.database.db, projectId, id);
    const verification = await this.check(row);
    if (verification.status !== 'AVAILABLE')
      throw new ConflictException(verification.reason ?? '历史执行目录无法校验');
    const manifest = (await readArtifactSources(this.database.db, [id])).get(id) ?? [];
    const source: HistoricalWorkspace = {
      kind: 'HISTORICAL',
      artifactId: id,
      runId: row.graph_run_id!,
      createdAt: row.created_at,
      sizeBytes: row.size_bytes,
      serverId: row.server_id ?? undefined,
      sources: manifest.map(({ repositoryId, ref, commitSha, path }) => ({
        repositoryId,
        ref,
        commitSha,
        checkoutPath: path,
      })),
    };
    return { ...source, fingerprint };
  }

  async confirmHistoricalWorkspace(
    db: Kysely<Database>,
    projectId: string,
    source: HistoricalWorkspace & { fingerprint: string },
  ) {
    const fixed = await this.historicalWorkspaceRow(db, projectId, source.artifactId);
    if (fixed.fingerprint !== source.fingerprint)
      throw new ConflictException('历史目录校验信息发生变化，请重新选择或预览');
    return fixed;
  }

  async stageHistoricalWorkspace(
    projectId: string,
    source: HistoricalWorkspace & { fingerprint: string },
    destination: string,
    signal: AbortSignal,
    target?: SshTarget,
  ) {
    const { row, physical } = await this.confirmHistoricalWorkspace(
      this.database.db,
      projectId,
      source,
    );
    if (!this.physical) throw new ConflictException('历史目录验证服务不可用');
    const treeAllowsLinks = allowsWorkspaceSnapshotLinks(physical);
    const key = archiveKey(row);
    if (key) {
      const archive = await this.archiveReceipt(key, row);
      signal.throwIfAborted();
      // A whole workspace uses the original archive, even after backup recovery. The
      // receiver hashes this private copy and compares the extracted directory manifest.
      const copy = async (local: string) => {
        await copyFile(archive.localArchive, local, constants.COPYFILE_EXCL);
        return { checksum: archive.checksum, sizeBytes: archive.sizeBytes };
      };
      if (target) await this.physical.relayArchive(target, destination, signal, copy);
      else await copy(destination);
      return {
        checksum: archive.checksum,
        sizeBytes: archive.sizeBytes,
        treeChecksum: physical.sha256!,
        treeSize: physical.sizeBytes!,
        ...(treeAllowsLinks && { treeAllowsLinks }),
      };
    }
    const receipt = target
      ? await this.physical.stageRemotePathArchive(physical, target, destination, '.', signal)
      : await this.physical.stageLocalPathArchive(physical, destination, '.', signal);
    return {
      ...receipt,
      treeChecksum: physical.sha256!,
      treeSize: physical.sizeBytes!,
      ...(treeAllowsLinks && { treeAllowsLinks }),
    };
  }

  private async recordCheck(row: Instance, check: Verification, userId?: string) {
    await this.database.db
      .updateTable('artifacts')
      .set({
        verification_status: check.status,
        verification_reason: check.reason?.slice(0, 500) ?? null,
        verified_at: Date.now(),
        verified_by: userId ?? null,
      })
      .where('id', '=', row.id)
      .where('lifecycle_state', '=', 'ACTIVE')
      .execute();
  }

  async deployableIn(
    db: Kysely<Database>,
    runId: string,
    checkArchive = false,
    managedCompose = false,
    rootRunId?: string,
    instanceIds?: readonly string[],
  ) {
    const rows = await db
      .selectFrom('artifacts')
      .selectAll()
      .where('pipeline_run_id', '=', runId)
      .$if(Boolean(instanceIds), (query) => query.where('id', 'in', [...instanceIds!]))
      .where((eb) =>
        eb.or([
          eb('temporary_root_id', 'is', null),
          ...(rootRunId ? [eb('temporary_root_id', '=', rootRunId)] : []),
        ]),
      )
      .orderBy('id')
      .execute();
    const eligible = rows.filter((row) => hasDeployableMetadata(row, managedCompose));
    const available = checkArchive
      ? (
          await Promise.all(
            eligible.map(async (row) => {
              if (!row.physical_json && row.storage_type === 'REGISTRY_IMAGE') return row;
              const check = await this.check(row);
              if (db === this.database.db) await this.recordCheck(row, check);
              return check.status === 'AVAILABLE' ? row : null;
            }),
          )
        ).filter((row) => row !== null)
      : eligible;
    return available.map((row) => ({
      id: row.id,
      serverId: applicationServer(row),
      fingerprint: deploymentFingerprint(row),
      name: row.artifact_name,
      kind: row.artifact_kind ?? row.artifact_type,
    }));
  }

  async managedCompose(snapshot: PipelineSnapshot) {
    if (!snapshot.managedCompose) return undefined;
    return readManagedCompose(
      this.database.db,
      snapshot.serviceId,
      snapshot.environmentId,
      snapshot.managedCompose,
    );
  }

  async verifyFileSelection(physicalJson: string | null, path?: string) {
    if (this.physical)
      await this.physical.verifyPathSelection(physicalOf({ physical_json: physicalJson }), path);
    else if (path) throw new ConflictException('文件产物校验适配器不可用');
  }

  async verifyDeploymentFileSelection(row: FileSelectionRow, path?: string) {
    const workspace = archivedWorkspace(physicalOf(row), row.storage_type);
    if (!workspace) return this.verifyFileSelection(row.physical_json, path);
    if (!path || path === '.') return; // The whole archive was verified during instance selection.
    const key = archiveKey(row);
    if (!key || !this.physical) throw new ConflictException('缺少可验证的工作目录归档');
    try {
      await this.physical.verifyArchivedWorkspaceSelection(
        workspace,
        await this.archiveReceipt(key, row),
        path,
      );
    } catch (error) {
      if (!(error instanceof NotFoundException)) throw error;
      throw new ConflictException(error.message);
    }
  }

  async forDeployment(
    snapshot: PipelineSnapshot,
    serverId: string,
    target?: SshTarget,
  ): Promise<DeploymentArtifact> {
    const bindings = snapshot.graphDeployment?.imageBindings;
    if (!bindings) return this.deploymentArtifact(snapshot, serverId, target);
    const entries = Object.entries(bindings);
    const references = snapshot.deploymentArtifacts ?? [];
    if (
      entries.length < 2 ||
      entries.length !== references.length ||
      new Set(entries.map(([, name]) => name)).size !== entries.length ||
      new Set(references.map(({ id }) => id)).size !== entries.length ||
      entries.some(([variable]) => !/^VEYOPS_IMAGE_[A-Z0-9_]+$/.test(variable))
    )
      throw new ConflictException('Compose 缺少完整的已确认镜像组');
    const pins: Record<string, DeploymentArtifact> = {};
    for (const [variable, name] of entries) {
      const matches = references.filter((entry) => entry.name === name);
      const reference = matches[0];
      if (matches.length !== 1 || !reference || reference.serverId !== serverId)
        throw new ConflictException('Compose 缺少同一执行服务器上的固定镜像');
      const artifact = await this.deploymentArtifact(
        { ...snapshot, deploymentArtifacts: [reference] },
        serverId,
        target,
      );
      if (
        !artifact.imageId ||
        !artifact.imageReference ||
        artifact.physical?.location !== 'DOCKER_ENGINE'
      )
        throw new ConflictException('Compose 镜像组只接受已验证的目标端 Docker 镜像');
      pins[variable] = artifact;
    }
    return { ...Object.values(pins)[0]!, pins };
  }

  private async deploymentArtifact(
    snapshot: PipelineSnapshot,
    serverId: string,
    target?: SshTarget,
  ): Promise<DeploymentArtifact> {
    const candidates = snapshot.deploymentArtifacts?.filter(
      (artifact) => artifact.serverId === null || artifact.serverId === serverId,
    );
    if (!snapshot.sourceBuildTaskId || candidates?.length !== 1)
      throw new ConflictException('目标必须对应唯一的已归档构建产物');
    const candidate = candidates[0]!;
    const lookup = this.database.db
      .selectFrom('artifacts')
      .innerJoin('pipeline_runs', 'pipeline_runs.id', 'artifacts.pipeline_run_id')
      .innerJoin('tasks', 'tasks.id', 'pipeline_runs.task_id')
      .selectAll('artifacts')
      .select('tasks.payload_json as build_payload')
      .where('artifacts.id', '=', candidate.id)
      .where('pipeline_runs.task_id', '=', snapshot.sourceBuildTaskId)
      .where('tasks.status', 'in', ['SUCCESS', 'PARTIAL_FAILED'])
      .where('pipeline_runs.environment_id', '=', snapshot.environmentId)
      .where('pipeline_runs.commit_sha', '=', snapshot.commitSha)
      .where('artifacts.project_id', '=', snapshot.projectId)
      .where('artifacts.artifact_type', '=', snapshot.definition.artifactType)
      .where('artifacts.source_commit', '=', snapshot.commitSha);
    const row = await (
      snapshot.artifactServiceScope
        ? lookup
            .where('pipeline_runs.project_id', '=', snapshot.projectId)
            .whereRef('pipeline_runs.service_id', '=', 'artifacts.service_id')
            .where(
              artifactServiceScope('artifacts', snapshot.serviceId, snapshot.artifactDefinitionId),
            )
        : lookup
            .where('pipeline_runs.pipeline_id', '=', snapshot.pipelineId)
            .where('artifacts.service_id', '=', snapshot.serviceId)
    ).executeTakeFirst();
    if (
      !row ||
      (candidate.name !== undefined && candidate.name !== row.artifact_name) ||
      applicationServer(row) !== (candidate.sourceServerId ?? candidate.serverId) ||
      (row.temporary_root_id && row.temporary_root_id !== snapshot.artifactRootRunId) ||
      !hasDeployableMetadata(
        row,
        Boolean(snapshot.managedCompose || snapshot.graphDeployment?.template),
      )
    )
      throw new ConflictException('构建产物不可发布或与当前任务范围不一致');
    if (candidate.fingerprint && candidate.fingerprint !== deploymentFingerprint(row))
      throw new ConflictException('已确认的构建产物校验信息发生变化');
    const physical = physicalOf(row);
    const workspace = archivedWorkspace(physical, row.storage_type);
    if (!workspace && snapshot.graphDeployment?.method === 'FILE')
      await this.verifyFileSelection(row.physical_json, snapshot.graphDeployment.artifactPath);
    if (physical && !workspace) {
      const check = await this.check(row, physical.serverId === target?.id ? target : undefined);
      await this.recordCheck(row, check);
      if (check.status !== 'AVAILABLE')
        throw new ConflictException(check.reason ?? '已确认的产物实物不可用');
    }
    if (row.server_id) {
      const successful = await this.database.db
        .selectFrom('task_targets')
        .select('id')
        .where('task_id', '=', snapshot.sourceBuildTaskId)
        .where('server_id', '=', row.server_id)
        .where('status', '=', 'SUCCESS')
        .executeTakeFirst();
      if (!successful) throw new ConflictException('产物来源目标构建未成功');
    }
    if (
      !snapshot.managedCompose &&
      !snapshot.graphDeployment?.template &&
      row.compose_yaml &&
      checksumOf(row.compose_yaml) !== row.compose_checksum
    )
      throw new ConflictException('Compose 配置未通过完整性校验');
    if (row.compose_artifact_id && !snapshot.managedCompose && !snapshot.graphDeployment?.template)
      await this.assertArchivedComposeScope(
        this.database.db,
        snapshot.projectId,
        snapshot.serviceId,
        row,
      );
    const key = row.pruned_at === null ? archiveKey(row) : null;
    const registry = row.storage_type === 'REGISTRY_IMAGE';
    const archive = key && !registry ? await this.verifiedArchive(key, row) : undefined;
    const offlineImage =
      registry &&
      key &&
      row.archive_image_id &&
      digest.test(row.archive_image_id) &&
      row.archive_image_platform &&
      imagePlatform.test(row.archive_image_platform) &&
      row.image_tag &&
      registryTag.test(row.image_tag)
        ? {
            reference: `${row.storage_key.slice(0, row.storage_key.indexOf('@'))}:${row.image_tag}`,
            imageId: row.archive_image_id,
            platform: row.archive_image_platform,
            readArchive: () => this.verifiedArchive(key, row),
          }
        : undefined;
    return {
      id: row.id,
      physical,
      ...archive,
      ...(workspace && archive && { workspaceArchive: archive }),
      offlineImage,
      composeYaml: row.compose_yaml ?? undefined,
      composeTemplate: archivedComposeTemplate(
        row.build_payload,
        row.artifact_name,
        row.compose_checksum,
        row.compose_artifact_id,
      ),
      imageReference: row.artifact_type === 'DOCKER_IMAGE' ? row.storage_key : undefined,
      imageId: isLocalImage(row.storage_type) ? (row.image_digest ?? undefined) : undefined,
    };
  }

  private async archiveReceipt(key: string, row: ArchiveRow): Promise<WorkspaceDeploymentArchive> {
    if (
      !row.checksum ||
      !sha256.test(row.checksum) ||
      !row.size_bytes ||
      !Number.isSafeInteger(row.size_bytes)
    )
      throw new ConflictException('缺少有效的归档校验信息');
    const localArchive = await this.resolveArchive(key);
    return { localArchive, checksum: row.checksum, sizeBytes: row.size_bytes };
  }

  private async verifiedArchive(key: string, row: ArchiveRow) {
    const archive = await this.archiveReceipt(key, row);
    const { localArchive, checksum, sizeBytes } = archive;
    const file = await open(localArchive, constants.O_RDONLY | (constants.O_NOFOLLOW || 0)).catch(
      () => null,
    );
    if (!file) throw new NotFoundException('产物归档不存在或无法读取');
    try {
      const stat = await file.stat();
      if (!stat.isFile() || stat.size !== sizeBytes)
        throw new ConflictException('产物归档大小与记录不一致');
      const hash = createHash('sha256');
      try {
        for await (const chunk of file.createReadStream({ autoClose: false }))
          hash.update(chunk as Buffer);
      } catch {
        throw new ConflictException('产物归档读取失败');
      }
      if (hash.digest('hex') !== checksum) throw new ConflictException('产物归档未通过完整性校验');
      return archive;
    } finally {
      await file.close();
    }
  }

  async download(id: string) {
    const row = await this.database.db
      .selectFrom('artifacts')
      .selectAll()
      .where('id', '=', id)
      .executeTakeFirst();
    const key =
      row &&
      row.pruned_at === null &&
      row.lifecycle_state === 'ACTIVE' &&
      row.temporary_root_id === null &&
      archiveKey(row);
    if (!key) throw new NotFoundException('该产物没有可下载的归档');
    const resolved = await this.resolveArchive(key);
    const file = await open(resolved, constants.O_RDONLY | (constants.O_NOFOLLOW || 0)).catch(
      () => null,
    );
    if (!file) throw new NotFoundException('产物归档不存在');
    try {
      const stat = await file.stat();
      if (!stat.isFile()) throw new NotFoundException('产物归档不存在');
      if (row.size_bytes !== null && stat.size !== row.size_bytes)
        throw new ConflictException('产物归档大小与记录不一致');
      if (row.checksum && sha256.test(row.checksum)) {
        const hash = createHash('sha256');
        for await (const chunk of file.createReadStream({ start: 0, autoClose: false }))
          hash.update(chunk as Buffer);
        if (hash.digest('hex') !== row.checksum)
          throw new ConflictException('产物归档未通过完整性校验');
      }
      const extension = key.endsWith('.tar.gz') ? 'tar.gz' : 'tar';
      const commit = /^[a-f0-9]{40,64}$/i.test(row.source_commit ?? '')
        ? row.source_commit!.slice(0, 12) + '-'
        : '';
      const filename = `veyops-${commit}${id}.${extension}`;
      return {
        file: new StreamableFile(file.createReadStream({ start: 0 }), {
          type: extension === 'tar.gz' ? 'application/gzip' : 'application/x-tar',
          disposition: `attachment; filename="${filename}"`,
          length: stat.size,
        }).setErrorLogger(() => undefined),
        checksum: row.checksum,
      };
    } catch (error) {
      await file.close();
      throw error;
    }
  }

  private async resolveArchive(key: string) {
    const dataRoot = await realpath(dataDirectory).catch(() => null);
    const artifactRoot = dataRoot && join(dataRoot, 'artifacts');
    if (!artifactRoot || (await realpath(artifactRoot).catch(() => null)) !== artifactRoot)
      throw new NotFoundException('产物归档不存在');
    const resolved = await realpath(join(artifactRoot, key)).catch(() => null);
    if (!resolved || dirname(resolved) !== artifactRoot || basename(resolved) !== key)
      throw new NotFoundException('产物归档不存在');
    return resolved;
  }
}
class VerifyArtifactsDto {
  @IsOptional()
  @IsArray()
  @ArrayMaxSize(100)
  @ArrayUnique()
  @IsUUID(undefined, { each: true })
  instanceIds?: string[];
}

class CheckSelectionDto {
  @IsUUID() projectId!: string;
  @IsArray()
  @ArrayMaxSize(100)
  @ArrayUnique()
  @IsUUID(undefined, { each: true })
  serverIds!: string[];
}

@Controller('artifacts')
export class ArtifactsController {
  constructor(private readonly service: ArtifactsService) {}
  @Get() list(@Query() filters: ArtifactFilters) {
    return this.service.list(filters.projectId, filters.pipelineRunId, filters);
  }
  @Get('choices')
  choices(@Query() filters: ArtifactChoiceFilters) {
    return this.service.choices(filters);
  }
  @Get('builds')
  builds(@Query() filters: ArtifactBuildFilters) {
    return this.service.builds(filters, filters.definitions);
  }
  @Get('builds/:runId/versions')
  buildVersions(@Param('runId', ParseUUIDPipe) id: string, @Query() filters: ArtifactBuildFilters) {
    return this.service.buildVersions(filters, id);
  }
  @Get(':id')
  detail(@Param('id', ParseUUIDPipe) id: string) {
    return this.service.detail(id);
  }
  @Post(':id/check-selection')
  @Roles('ADMIN', 'OPERATOR')
  checkSelection(@Param('id', ParseUUIDPipe) id: string, @Body() body: CheckSelectionDto) {
    return this.service.checkSelection(body.projectId, id, body.serverIds);
  }
  @Post(':id/verify')
  @Roles('ADMIN', 'OPERATOR')
  verify(
    @Param('id', ParseUUIDPipe) id: string,
    @Body() body: VerifyArtifactsDto,
    @Req() req: AuthRequest,
  ) {
    return this.service.checkInstances(id, body.instanceIds, req.user.id);
  }
  @Get(':id/download')
  @Header('Cache-Control', 'private, no-store')
  async download(
    @Param('id', ParseUUIDPipe) id: string,
    @Res({ passthrough: true }) res: Response,
  ) {
    const { file, checksum } = await this.service.download(id);
    if (checksum && /^[a-f0-9]{64}$/i.test(checksum)) res.setHeader('X-Artifact-SHA256', checksum);
    return file;
  }
}
