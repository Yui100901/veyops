import { BadRequestException, ConflictException, Injectable, Logger } from '@nestjs/common';
import { createHash, randomUUID } from 'node:crypto';
import { isUUID } from 'class-validator';
import type { Kysely, Selectable, Transaction } from 'kysely';
import { DatabaseService } from '../../core/database/database.service';
import type { ArtifactsTable, Database } from '../../core/database/schema';
import { ExecutionPlanIssueError } from '../../core/execution-plan-issue';
import { resolveExecutionVariables } from '../../infrastructure/execution-variables';
import { SshExecutionError, type SshTarget } from '../../infrastructure/ssh/ssh.service';
import { artifactIdentity } from '../artifacts/artifact-identities';
import {
  assertArtifactDefinitionService,
  requireArtifactDefinition,
} from '../artifacts/artifact-definitions.service';
import {
  artifactEnvironmentNames,
  artifactEnvironmentPrefix,
  artifactEnvironmentVariable,
  legacyArtifactEnvironmentVariable,
} from '../artifacts/artifact-environment-variable';
import { artifactServiceScope } from '../artifacts/artifact-service-scope';
import { artifactRelativePath } from '../artifacts/artifact-relative-path';
import {
  ArtifactPhysicalService,
  allowsWorkspaceSnapshotLinks,
  type ArtifactPhysical,
} from '../artifacts/artifact-physical.service';
import {
  ArtifactsService,
  deploymentFingerprint,
  replicaContent,
  type HistoricalWorkspace,
} from '../artifacts/artifacts.service';
import { BuildsService, type BuildSession } from '../builds/builds.service';
import { CredentialsService } from '../credentials/credentials.service';
import {
  confirmDeploymentMembers,
  directDeploymentSelection,
  selectedServerIds,
  type DeploymentSelection,
} from '../deployment-targets/deployment-selection';
import {
  deliveryExecutionProfile,
  graphDeliveryEnvironment,
  graphUnscopedArtifactService,
  type DeliveryExecutionProfile,
} from '../pipelines/delivery-execution-profile';
import { PipelineDefinitionDto } from '../pipelines/pipeline.dto';
import { assertGraphCompose } from '../pipelines/graph-compose';
import type { PipelineSnapshot } from '../pipelines/pipeline.types';
import { PipelinesService } from '../pipelines/pipelines.service';
import { normalizeRelativePath } from '../pipelines/pipeline.validation';
import {
  resolveEnvironmentSet,
  type FrozenEnvironmentSet,
} from '../projects/environment-sets.service';
import { RepositoryMetadataService } from '../projects/repository-metadata.service';
import { ServersService } from '../servers/servers.service';
import { SystemSettingsService } from '../system/system-settings.service';
import { redactTaskLog } from '../tasks/task-log.service';
import type { CreateTaskInput, TaskExecutionContext, TaskRecord } from '../tasks/tasks.types';
import type { GraphFlow, GraphNode, GraphTargetFact } from './execution-graph-definition';
import {
  assertAutomaticTargets,
  assertGraphAutomation,
  graphCheckoutEvent,
  type GraphAutomation,
} from './graph-automatic-delivery';
import {
  environmentFilePath,
  environmentSetSummary,
  graphVariableSources,
  mergeEnvironmentSet,
  mergeGraphNodeEnvironment,
  resolveOrderedGraphEnvironmentFiles,
  type GraphEnvironmentFilePin,
  type OrderedGraphEnvironmentFile,
  type GraphVariableSnapshot,
} from './graph-environment';
import { safeGraphEnvironmentKey } from './graph-fields';
import {
  FlowWorkspaceService,
  type FlowCheckout,
  type FlowWorkspacePlacement,
} from './flow-workspace.service';
import type { GraphInputsDto } from './graph-runner.controller';
import {
  graphGateHash,
  sameIds,
  type GraphGateDecision,
  type GraphGateScope,
} from './graph-release-gates';
import {
  fixedFlowServerIds,
  simplifiedEffectiveFinish,
  simplifiedArtifactParameterKey,
  simplifiedEnvironmentEntries,
  simplifiedComposeImageVariable,
  simplifiedImageName,
  simplifiedReleaseImages,
  simplifiedWorkspaceRetention,
  legacySimplifiedSourceDirectory,
  simplifiedUsesWorkspace,
  simplifiedWorkspaceInput,
  type SimplifiedFinish,
  type SimplifiedStart,
  type HistoricalSimplifiedExecution,
  type HistoricalSimplifiedRelease,
} from './simplified-flow-definition';
import {
  graphTriggerVariables,
  unversionedArtifactCommit,
  unversionedArtifactRepository,
} from './graph-workspace';

const workspaceArtifact = 'workspace';
export const flowImageTagVariable = 'VEYOPS_IMAGE_TAG';

export function flowImageTag(runId: string) {
  return `run-${runId}`;
}

type FlowRunIdentity = {
  id: string;
  project_id: string;
  flow_id: string;
  version: number;
  created_by: string;
  configuration_hash: string;
};
type NodeRunIdentity = { id: string; node_id: string };
type FixedRelease = {
  nodeId: string;
  serviceId: string;
  targets: DeploymentSelection;
  serverIds: string[];
  artifactId?: string;
  pathArtifactDefinitionId?: string;
  artifactTransfer?: {
    sourceServerId?: string;
    sourceServerName?: string;
    mode: 'DIRECT_OR_MANAGER' | 'MANAGER' | 'SAME_SERVER';
  };
  knownHash?: string;
  planHash: string;
  method: 'FILE' | 'COMPOSE';
  image?: { id: string; name: string };
  images?: { id: string; name: string }[];
  path: string;
  workspaceComposePath?: string;
  composeArtifactDefinitionId?: string;
  rollbackBaseline?: Record<string, string>;
  requireApproval: boolean;
  requireCodeReview: boolean;
  profile: DeliveryExecutionProfile;
};

export type FixedPathArtifact = {
  id: string;
  name: string;
  kind: 'FILE' | 'DIRECTORY';
  relativePath: string;
};

type FixedArtifactInput = {
  key: string;
  environmentVariable?: string;
  legacyEnvironmentVariable?: string;
  parameterId?: string;
  artifactDefinitionId: string;
  kind: 'FILE' | 'DIRECTORY' | 'DOCKER_IMAGE';
  name: string;
  source: 'CURRENT' | 'FIXED' | 'UPSTREAM' | 'RUN_PARAMETER';
  relativePath?: string;
  artifactId?: string;
  fingerprint?: string;
  sourceRunId?: string;
  sourceCommit?: string;
  sourceServerId?: string;
  replicas?: { id: string; fingerprint: string; sourceServerId?: string }[];
  buildNodeId?: string;
  imageName?: string;
};

type FlowImageOutput = NonNullable<SimplifiedFinish['images']>[number] & {
  push?: { registryId: string; registryUrl: string; repository?: string };
};

// One immutable input selection per preview or confirmation. Target-specific checks stay in plan().
export class SimplifiedBatchInputs {
  flow?: GraphFlow;
  readonly checkouts = new Map<
    string,
    ReturnType<RepositoryMetadataService['planGraphCheckout']>
  >();
  readonly environmentFiles = new Map<
    string,
    ReturnType<RepositoryMetadataService['inspectGraphEnvironmentFile']>
  >();
  workspace?: ReturnType<ArtifactsService['planHistoricalWorkspace']>;
  releaseArtifact?: ReturnType<PipelinesService['deliveryArtifactBuild']>;
  artifacts?: Promise<FixedArtifactInput[]>;
}

export type SimplifiedRunPlan = {
  placement: FlowWorkspacePlacement;
  targetFacts?: Partial<Record<GraphTargetFact, string>>;
  serviceId?: string;
  buildSelection?: DeploymentSelection;
  sources: (FlowCheckout & { id: string })[];
  workspaceSource?: HistoricalWorkspace & { fingerprint: string };
  environment: GraphVariableSnapshot;
  dotenv?: GraphEnvironmentFilePin;
  environmentFiles?: OrderedGraphEnvironmentFile[];
  environmentEntries?: RunEnvironmentEntry[];
  finish: SimplifiedFinish;
  artifactInputs?: FixedArtifactInput[];
  imageOutputs?: FlowImageOutput[];
  workspaceArtifactName?: string;
  workspaceArtifactRelativePath?: string;
  pathArtifacts?: FixedPathArtifact[];
  composeArtifacts?: Record<string, FixedPathArtifact>;
  release?: FixedRelease;
  value?: string;
  automation?: GraphAutomation;
  trigger?: Record<string, unknown>;
};

export function publicFlowArtifacts(plan: SimplifiedRunPlan) {
  return plan.artifactInputs?.map(
    ({
      key,
      artifactDefinitionId,
      kind,
      name,
      source,
      artifactId,
      sourceRunId,
      sourceCommit,
      environmentVariable,
      legacyEnvironmentVariable,
      parameterId,
    }) => ({
      key,
      artifactDefinitionId,
      kind,
      name,
      source,
      artifactId,
      sourceRunId,
      sourceCommit,
      environmentVariable: environmentVariable ?? legacyArtifactEnvironmentVariable(key),
      legacyEnvironmentVariable,
      parameterId: parameterId ?? simplifiedArtifactParameterKey({ key, artifactDefinitionId }),
    }),
  );
}

type RunEnvironmentEntry =
  | ({ kind: 'SET' } & NonNullable<ReturnType<typeof environmentSetSummary>>)
  | ({ kind: 'FILE' } & GraphEnvironmentFilePin)
  | { kind: 'VARIABLE'; key: string; isSecret: boolean };

export function legacyWorkspaceDisposition(finish: SimplifiedFinish, currentFileRelease: boolean) {
  if (finish.saveWorkspace === false) return currentFileRelease ? 'RUN' : 'OFF';
  // Only snapshots confirmed before the setting was removed can still contain this key.
  return Reflect.get(finish, 'retention') === 'RUN' ? 'RUN' : 'PERSISTENT';
}

export function shouldCleanWorkspace(finish: SimplifiedFinish, status: string) {
  if (finish.workspaceRetention === 'ALWAYS_CLEAN') return true;
  return (
    finish.workspaceRetention === 'KEEP_ON_FAILURE' &&
    (status === 'SUCCESS' || status === 'CANCELLED')
  );
}

export type SimplifiedSnapshotRequest = {
  workspace: boolean;
  pathArtifactDefinitionIds?: string[];
  imageIds: string[];
  expectedImageId?: string;
  expectedImageIds?: Record<string, string>;
  buildInputs?: Record<string, import('../image-rebuilds/build-source').BuildInputs>;
  checkoutCompleted: boolean;
};

export type SimplifiedActionPayload = {
  runId: string;
  projectId: string;
  nodeId: string;
  node: GraphNode;
  stage: 'ACTION' | 'SNAPSHOT';
  priorWorkspacePath?: string;
  snapshot?: SimplifiedSnapshotRequest;
  plan: SimplifiedRunPlan;
};

type Facts = Record<string, unknown> & { workspacePath?: string; snapshotReady?: boolean };

function releaseImageEntries(release?: FixedRelease) {
  return release?.images ?? (release?.image ? [release.image] : []);
}

function assertSingleReleaseServer(plan: SimplifiedRunPlan) {
  if (
    plan.release &&
    (plan.placement.location !== 'TARGET' ||
      !sameIds(plan.release.serverIds, [plan.placement.target.id]) ||
      !sameIds(plan.release.targets.serverIds, [plan.placement.target.id]) ||
      plan.release.targets.groupIds.length)
  )
    throw new ConflictException('构建与发布必须使用同一台执行服务器，请重新发布执行流');
}

export function publicWorkspaceSource(plan: SimplifiedRunPlan) {
  const source = plan.workspaceSource;
  return source
    ? {
        kind: source.kind,
        artifactId: source.artifactId,
        runId: source.runId,
        createdAt: source.createdAt,
        sizeBytes: source.sizeBytes,
        serverId: source.serverId,
        sources: source.sources,
      }
    : { kind: 'NEW' as const };
}

@Injectable()
export class SimplifiedFlowRunService {
  private readonly logger = new Logger(SimplifiedFlowRunService.name);

  constructor(
    private readonly database: DatabaseService,
    private readonly workspaces: FlowWorkspaceService,
    private readonly metadata: RepositoryMetadataService,
    private readonly settings: SystemSettingsService,
    private readonly credentials: CredentialsService,
    private readonly servers: ServersService,
    private readonly builds: BuildsService,
    private readonly artifacts: ArtifactsService,
    private readonly physical: ArtifactPhysicalService,
    private readonly pipelines: PipelinesService,
  ) {}

  readTargetFacts(target: Extract<FlowWorkspacePlacement, { location: 'TARGET' }>['target']) {
    return this.workspaces.readTargetFacts(target);
  }

  async plan(
    projectId: string,
    flow: GraphFlow,
    version: number,
    input: GraphInputsDto,
    trigger?: Record<string, unknown>,
    automation?: GraphAutomation,
    batchServerId?: string,
    operationPlan = false,
    batch?: SimplifiedBatchInputs,
  ) {
    const start = flow.nodes.find(({ type }) => type === 'START')!;
    const {
      sources = [],
      execution,
      environmentSetId,
      variables = [],
      dotenv,
      release,
    } = start.start ?? {};
    const releaseNode = flow.nodes.find(
      ({ type }) => type === 'DEPLOY_ARTIFACT' || type === 'ROLLBACK_ARTIFACT',
    );
    // Published definitions can still contain these fields. Draft writes use the current DTO.
    const legacyRelease = release as HistoricalSimplifiedRelease | undefined;
    const legacyExecution = execution as HistoricalSimplifiedExecution | undefined;
    const workspaceInput = simplifiedWorkspaceInput(flow);
    const issue = (
      code: 'REPOSITORY' | 'BUILD_TARGET' | 'RELEASE_TARGET' | 'CONFIGURATION' | 'ARTIFACT',
      fieldId: string,
      message: string,
    ) =>
      new ExecutionPlanIssueError({
        code,
        fieldId,
        parameterId:
          code === 'ARTIFACT'
            ? fieldId === 'workspaceArtifactId'
              ? fieldId
              : 'artifactId'
            : undefined,
        message,
        nodeId: start.id,
        nodeName: start.name,
        flowId: flow.id,
      });
    const hasWorkspaceActions = simplifiedUsesWorkspace(flow.nodes);
    const previousTargets = legacyRelease?.targets;
    const previousServerId =
      previousTargets?.serverIds?.length === 1 && !previousTargets.groupIds?.length
        ? previousTargets.serverIds[0]
        : undefined;
    const fixed = [...fixedFlowServerIds(execution)];
    if (!fixed.length && !hasWorkspaceActions && previousServerId) fixed.push(previousServerId);
    const selected = batchServerId ? [batchServerId] : input.serverIds;
    const serverId = selected?.[0] ?? (fixed.length === 1 ? fixed[0] : undefined);
    if (
      legacyExecution?.location === 'MANAGER' ||
      legacyExecution?.groupId ||
      (previousTargets && previousServerId !== serverId)
    ) {
      throw issue(
        'BUILD_TARGET',
        'start.execution.serverId',
        '请选择唯一的执行服务器并重新发布执行流。跨服务器交付请拆成两条依赖链。',
      );
    }
    if (automation && (!fixed.length || (automation.kind !== 'UPSTREAM' && fixed.length !== 1)))
      throw issue(
        'BUILD_TARGET',
        'start.execution.serverId',
        automation.kind === 'UPSTREAM'
          ? '上游触发需要固定执行服务器'
          : '自动触发需要固定一台执行服务器',
      );
    if (
      !serverId ||
      (fixed.length > 1 && !batchServerId) ||
      (selected && selected.length !== 1) ||
      (fixed.length > 0 && !fixed.includes(serverId))
    )
      throw issue(
        'BUILD_TARGET',
        'start.execution.serverId',
        fixed.length > 1 ? '请按服务器预览已配置的执行目标' : '请从可用的执行服务器中选择本次目标',
      );
    const buildSelection = directDeploymentSelection({ serverIds: [serverId] }, 1)!;
    const requiresArtifact = release?.artifactSource === 'RUN_PARAMETER';
    const ordered = start.start?.environmentEntries !== undefined;
    const allowed = new Set([
      ...(start.start?.artifacts ?? [])
        .filter(({ source }) => source === 'RUN_PARAMETER')
        .map(simplifiedArtifactParameterKey),
      ...(operationPlan && !ordered
        ? variables
            .filter((entry) => entry.allowOverride && !entry.credentialId)
            .map(({ key }) => 'var:' + key)
        : []),
      ...(requiresArtifact || release?.allowArtifactOverride ? ['artifactId'] : []),
      ...(workspaceInput ? ['workspaceArtifactId'] : []),
    ]);
    const overrides = input.parameters ?? {};
    if (Object.keys(overrides).some((key) => key.startsWith('git:')))
      throw issue(
        'CONFIGURATION',
        'sources',
        'Git 版本由已发布的开始节点配置，请调整草稿后重新发布',
      );
    if (overrides.workspaceArtifactId !== undefined && !workspaceInput)
      throw issue('ARTIFACT', 'workspaceArtifactId', '此入口不支持从历史工作区重建');
    if (
      Object.keys(overrides).some((key) => !allowed.has(key)) ||
      Object.entries(input).some(
        ([key, value]) =>
          value !== undefined && !['value', 'parameters', 'serverIds'].includes(key),
      )
    )
      throw issue('CONFIGURATION', 'start', '运行参数必须由流程入口声明，环境变量请在开始节点配置');
    if (workspaceInput?.required && overrides.workspaceArtifactId === undefined)
      throw issue(
        'ARTIFACT',
        'workspaceArtifactId',
        '请选择当前项目的历史执行目录。没有可选目录时，请先运行可生成目录产物的构建',
      );
    const historical = overrides.workspaceArtifactId;
    if (historical !== undefined && (typeof historical !== 'string' || !isUUID(historical)))
      throw issue('ARTIFACT', 'workspaceArtifactId', '请选择有效的历史目录实例');
    const loadWorkspace = (id: string) => this.artifacts.planHistoricalWorkspace(projectId, id);
    const workspaceSource =
      historical === undefined
        ? undefined
        : await (
            batch ? (batch.workspace ??= loadWorkspace(historical)) : loadWorkspace(historical)
          ).catch((error: unknown) => {
            throw issue(
              'ARTIFACT',
              'workspaceArtifactId',
              error instanceof Error ? error.message : '无法核对历史目录',
            );
          });
    const useUpstreamArtifact =
      releaseNode && automation?.kind === 'UPSTREAM' && release?.useUpstreamArtifact;
    const upstreamArtifact = useUpstreamArtifact ? trigger?.upstreamArtifactId : undefined;
    const upstreamPending = useUpstreamArtifact && trigger?.upstreamArtifactPending === true;
    const artifact = releaseNode
      ? (upstreamArtifact ?? overrides.artifactId ?? release?.artifactId)
      : undefined;
    if (useUpstreamArtifact && !upstreamArtifact && !upstreamPending)
      throw issue('RELEASE_TARGET', 'release', '关联运行未提供可重发的已登记产物');
    if (requiresArtifact && overrides.artifactId === undefined)
      throw issue('ARTIFACT', 'artifact', '请选择该服务的历史产物。没有可选产物时，请先运行构建');
    if (artifact !== undefined && (typeof artifact !== 'string' || !isUUID(artifact)))
      throw issue('ARTIFACT', 'artifact', '请选择有效的历史产物实例');
    const configuredFinish = simplifiedEffectiveFinish(
      flow.nodes,
      flow.nodes.find(({ type }) => type === 'END')?.finish ?? {},
      Boolean(artifact || upstreamPending),
    );
    const dockerBuilds = flow.nodes.filter(
      ({ type, build }) => type === 'BUILD' && build?.dockerfilePath,
    );
    const imageOutputs: FlowImageOutput[] = [];
    const pathOutputIds = [];
    for (const output of configuredFinish.artifacts ?? []) {
      const definition = await requireArtifactDefinition(
        this.database.db,
        projectId,
        output.artifactDefinitionId,
      );
      if (definition.kind !== 'DOCKER_IMAGE') {
        pathOutputIds.push(definition.id);
        continue;
      }
      const registry = output.pushRegistryId
        ? await this.database.db
            .selectFrom('registries')
            .select(['id', 'registry_url'])
            .where('id', '=', output.pushRegistryId)
            .executeTakeFirst()
        : undefined;
      if (output.pushRegistryId && !registry)
        throw issue('CONFIGURATION', 'finish.artifacts', '所选镜像仓库不可用');
      imageOutputs.push({
        id: definition.id,
        name: definition.slug,
        artifactDefinitionId: definition.id,
        source: output.buildNodeId ? 'BUILT_IN' : 'WORKSPACE',
        buildNodeId: output.buildNodeId,
        ...(registry && {
          push: {
            registryId: registry.id,
            registryUrl: registry.registry_url,
            repository: output.pushRepository,
          },
        }),
      });
    }
    const finish: SimplifiedFinish = {
      workspaceRetention: simplifiedWorkspaceRetention(configuredFinish),
      workspaceDefinitionId: configuredFinish.workspaceDefinitionId,
      pathArtifactDefinitionIds: configuredFinish.artifacts
        ? pathOutputIds
        : configuredFinish.pathArtifactDefinitionIds,
      artifacts: configuredFinish.artifacts,
      requireRelease: configuredFinish.requireRelease,
      images: configuredFinish.artifacts
        ? imageOutputs
        : configuredFinish.images?.map((image) => ({
            ...image,
            name: simplifiedImageName(image.name)!,
            ...(image.source === 'BUILT_IN' && !image.buildNodeId && dockerBuilds.length === 1
              ? { buildNodeId: dockerBuilds[0]!.id }
              : {}),
          })),
    };
    const workspaceDefinition = finish.workspaceDefinitionId
      ? await requireArtifactDefinition(this.database.db, projectId, finish.workspaceDefinitionId)
      : undefined;
    if (workspaceDefinition && workspaceDefinition.kind !== 'DIRECTORY')
      throw issue('ARTIFACT', 'finish.workspaceDefinitionId', '执行目录需要目录类型的产物定义');
    const loadPath = (id: string, field: string) =>
      this.pathArtifact(this.database.db, projectId, id).catch((error: unknown) => {
        throw issue('ARTIFACT', field, error instanceof Error ? error.message : '无法读取产物路径');
      });
    const pathArtifacts = await Promise.all(
      (finish.pathArtifactDefinitionIds ?? []).map((id) =>
        loadPath(id, 'finish.pathArtifactDefinitionIds'),
      ),
    );
    const linkedComposeIds = [
      ...new Set(
        [
          ...(finish.images ?? []).map(
            ({ composeArtifactDefinitionId }) => composeArtifactDefinitionId,
          ),
          release?.composeArtifactDefinitionId,
        ].filter((id): id is string => Boolean(id)),
      ),
    ];
    const composeArtifacts = await Promise.all(
      linkedComposeIds.map(async (id) => {
        const definition = await loadPath(id, 'finish.images');
        if (definition.kind !== 'FILE')
          throw issue('ARTIFACT', 'finish.images', 'Compose 需要文件类型的产物定义');
        return definition;
      }),
    );
    const event = graphCheckoutEvent(trigger);
    const defaults = await this.settings.get(projectId);
    const { slug: projectSlug } = await this.database.db
      .selectFrom('projects')
      .select('slug')
      .where('id', '=', projectId)
      .where('deleted_at', 'is', null)
      .executeTakeFirstOrThrow();
    let placement: FlowWorkspacePlacement;
    try {
      const ids = await selectedServerIds(this.database.db, buildSelection);
      const [target] = await this.servers.snapshot(ids, this.database.db, 'SSH');
      if (!target) throw new BadRequestException('请选择可用的执行服务器');
      placement = { location: 'TARGET', target, root: defaults.targetWorkspaceRoot, projectSlug };
      if (automation && (hasWorkspaceActions || releaseNode))
        await assertAutomaticTargets(this.database.db, [target]);
    } catch (error) {
      throw issue(
        'BUILD_TARGET',
        'start.execution.serverId',
        error instanceof Error ? error.message : '无法解析执行服务器',
      );
    }
    const fixedSources = await Promise.all(
      (workspaceSource ? [] : sources).map(async (entry) => {
        if (!entry.repositoryId) throw issue('REPOSITORY', 'sources', '请选择项目仓库');
        const ref = entry.ref;
        const matchingEvent =
          event &&
          (trigger?.sourceId === entry.id ||
            (trigger?.sourceId === undefined &&
              sources.filter(({ repositoryId }) => repositoryId === event.repositoryId).length ===
                1 &&
              entry.repositoryId === event.repositoryId))
            ? event
            : undefined;
        try {
          const checkout: Parameters<RepositoryMetadataService['planGraphCheckout']>[1] = {
            repositoryId: entry.repositoryId,
            mode: ref?.kind ?? 'BRANCH',
            branch: ref?.kind === 'BRANCH' ? ref.value : undefined,
            tag: ref?.kind === 'TAG' ? ref.value : undefined,
            commitSha: ref?.kind === 'COMMIT' ? ref.value : undefined,
            event: matchingEvent,
          };
          const key = JSON.stringify([
            process.env.VEYOPS_TARGET_GIT_GO_BINARY ? serverId : null,
            checkout,
          ]);
          let pinned = batch?.checkouts.get(key);
          if (!pinned) {
            pinned = process.env.VEYOPS_TARGET_GIT_GO_BINARY
              ? this.workspaces.planTargetSource(projectId, checkout, placement.target)
              : this.metadata.planGraphCheckout(projectId, checkout);
            batch?.checkouts.set(key, pinned);
          }
          const source = await pinned;
          return {
            id: entry.id,
            source,
            directory: legacySimplifiedSourceDirectory(
              source.access.clone_url,
              (entry as typeof entry & { parentDirectory?: string }).parentDirectory ?? '.',
            ),
          };
        } catch (error) {
          throw issue(
            'REPOSITORY',
            'sources',
            error instanceof Error ? error.message : '无法解析 Git 来源',
          );
        }
      }),
    );
    if (
      fixedSources.some((a, index) =>
        fixedSources
          .slice(index + 1)
          .some(
            (b) =>
              a.directory === b.directory ||
              a.directory.startsWith(b.directory + '/') ||
              b.directory.startsWith(a.directory + '/'),
          ),
      )
    )
      throw issue('REPOSITORY', 'sources', '源码目录重名或互相包含');
    const inputDefinitions = start.start?.artifacts;
    let artifactInputs: FixedArtifactInput[] | undefined;
    if (inputDefinitions) {
      const resolve = () =>
        this.planArtifactInputs(
          projectId,
          release?.serviceId,
          inputDefinitions,
          imageOutputs,
          overrides,
          trigger,
        );
      artifactInputs = await (batch ? (batch.artifacts ??= resolve()) : resolve());
    }
    const inspectFile = async (sourceId: string, rawPath: string, field: string) => {
      let source: Pick<FlowCheckout['source'], 'repositoryId' | 'commitSha'> | undefined =
        fixedSources.find(({ id }) => id === sourceId)?.source;
      if (workspaceSource) {
        const configured = sources.find(({ id }) => id === sourceId);
        const matches = workspaceSource.sources.filter(
          ({ repositoryId }) => repositoryId === configured?.repositoryId,
        );
        if (matches.length !== 1)
          throw issue(
            'ARTIFACT',
            'workspaceArtifactId',
            '所选历史目录不能唯一定位变量文件对应的仓库和提交',
          );
        source = matches[0];
      }
      const pin = source && {
        repositoryId: source.repositoryId,
        commitSha: source.commitSha,
        path: environmentFilePath(rawPath),
      };
      const readFile = (fixed: NonNullable<typeof pin>) => {
        const target =
          process.env.VEYOPS_TARGET_GIT_GO_BINARY && placement.location === 'TARGET'
            ? placement.target
            : undefined;
        const access = fixedSources.find(
          ({ source }) =>
            source.repositoryId === fixed.repositoryId && source.commitSha === fixed.commitSha,
        )?.source.access;
        const key = JSON.stringify([target?.id, fixed, access]);
        let inspected = batch?.environmentFiles.get(key);
        if (!inspected) {
          inspected = target
            ? this.workspaces
                .targetEnvironmentFile(projectId, fixed, access, target)
                .then((values) => values && { path: fixed.path, keys: Object.keys(values) })
            : this.metadata.inspectGraphEnvironmentFile(projectId, fixed, [fixed.path]);
          batch?.environmentFiles.set(key, inspected);
        }
        return inspected;
      };
      const file = pin && (await readFile(pin));
      if (!pin || !file)
        throw workspaceSource
          ? issue('ARTIFACT', 'workspaceArtifactId', '所选历史目录的固定源码缺少指定的变量文件')
          : issue('CONFIGURATION', field, '已确认的源码缺少指定的变量文件');
      return { pin, keys: file.keys.filter(safeGraphEnvironmentKey) };
    };
    const entries = simplifiedEnvironmentEntries(start.start);
    const fileIndex = entries.findIndex(({ kind }) => kind === 'FILE');
    if (automation && fileIndex >= 0)
      throw issue(
        'CONFIGURATION',
        ordered ? `start.environmentEntries.${fileIndex}.path` : 'start.dotenv.path',
        '自动执行不能使用仓库变量文件',
      );
    const resolved = ordered
      ? await this.freezeOrderedEnvironment(projectId, release?.serviceId, entries, inspectFile)
      : undefined;
    const legacySet =
      !ordered && environmentSetId
        ? await resolveEnvironmentSet(this.database.db, projectId, environmentSetId)
        : undefined;
    const environment =
      resolved?.environment ??
      (await this.freezeVariables(projectId, release?.serviceId, legacySet, variables, overrides));
    if (automation && Object.keys(environment.secretVariables).length)
      throw issue(
        'CONFIGURATION',
        ordered ? 'start.environmentEntries' : 'variables',
        '自动执行不能使用敏感变量',
      );
    const dotenvPin =
      !ordered && dotenv
        ? (await inspectFile(dotenv.sourceId, dotenv.path, 'start.dotenv.path')).pin
        : undefined;
    const environmentSets = resolved?.sets ?? (legacySet ? [legacySet] : []);
    let fixedRelease: FixedRelease | undefined;
    if (releaseNode) {
      if (!release?.serviceId) throw issue('RELEASE_TARGET', 'release', '请选择项目服务');
      if (releaseNode.type === 'ROLLBACK_ARTIFACT' && !artifact)
        throw issue('RELEASE_TARGET', 'release', '请选择已成功发布的回滚产物');
      if (
        !artifact &&
        !upstreamPending &&
        releaseNode.deploy?.method === 'COMPOSE' &&
        !simplifiedReleaseImages(finish, release).length
      )
        throw issue(
          'CONFIGURATION',
          'start.release.imageIds',
          '请在结束节点登记镜像，选择本次发布项后重新发布执行流',
        );
      if (
        !artifact &&
        !upstreamPending &&
        !hasWorkspaceActions &&
        releaseNode.deploy?.method !== 'COMPOSE'
      )
        throw issue('RELEASE_TARGET', 'release', '请指定已有产物或先配置生成发布内容的动作');
      fixedRelease = await this.planRelease({
        projectId,
        flow,
        version,
        node: releaseNode,
        release,
        projectWorkspace: `${defaults.targetWorkspaceRoot}/${projectSlug}`,
        environment,
        environmentFiles: resolved?.files,
        targets: buildSelection,
        batch,
        sources: fixedSources,
        artifactId: artifact,
        automation,
        finish,
      });
      fixedRelease.profile.graphReleaseEnvironmentFile = dotenvPin;
    }
    const plan: SimplifiedRunPlan = {
      placement,
      buildSelection,
      sources: fixedSources,
      workspaceSource,
      serviceId: release?.serviceId,
      environment,
      dotenv: dotenvPin,
      ...(resolved && { environmentEntries: resolved.entries }),
      ...(resolved?.files.length && { environmentFiles: resolved.files }),
      finish,
      artifactInputs,
      ...(imageOutputs.length > 0 && { imageOutputs }),
      ...(workspaceDefinition && {
        workspaceArtifactName: workspaceDefinition.slug,
        workspaceArtifactRelativePath: artifactRelativePath(
          workspaceDefinition.kind,
          workspaceDefinition.relative_path,
        )!,
      }),
      ...(pathArtifacts.length && { pathArtifacts }),
      ...(composeArtifacts.length && {
        composeArtifacts: Object.fromEntries(composeArtifacts.map((entry) => [entry.id, entry])),
      }),
      release: fixedRelease,
      automation,
      trigger,
      value: input.value === undefined ? undefined : redactTaskLog(input.value),
    };
    assertSingleReleaseServer(plan);
    const selectedSet = environmentSets.length === 1 ? environmentSets[0] : undefined;
    return {
      plan,
      selectedSet,
      environmentSets,
      environmentSet: environmentSetSummary(selectedSet),
    };
  }

  private async pathArtifact(
    db: Kysely<Database>,
    projectId: string,
    id: string,
  ): Promise<FixedPathArtifact> {
    const definition = await requireArtifactDefinition(db, projectId, id);
    if (definition.kind === 'DOCKER_IMAGE')
      throw new BadRequestException('请选择文件或目录类型的产物定义');
    return {
      id,
      name: definition.slug,
      kind: definition.kind,
      relativePath: artifactRelativePath(definition.kind, definition.relative_path)!,
    };
  }

  private async planArtifactInputs(
    projectId: string,
    serviceId: string | undefined,
    inputs: NonNullable<SimplifiedStart['artifacts']>,
    images: FlowImageOutput[],
    parameters: Record<string, unknown>,
    trigger: Record<string, unknown> | undefined,
  ) {
    const db = this.database.db;
    const bindings: FixedArtifactInput[] = [];
    const variableNames = new Set<string>();
    for (const [index, entry] of inputs.entries()) {
      const { key, artifactDefinitionId, source = 'CURRENT' } = entry;
      const parameterId = simplifiedArtifactParameterKey(entry);
      const issue = (message: string) =>
        new ExecutionPlanIssueError({
          code: 'ARTIFACT',
          fieldId: `start.artifacts.${index}`,
          parameterId,
          message,
        });
      const definition = await (serviceId
        ? assertArtifactDefinitionService(db, projectId, artifactDefinitionId, serviceId)
        : requireArtifactDefinition(db, projectId, artifactDefinitionId));
      const names = artifactEnvironmentNames(definition.slug, key);
      for (const name of Object.values(names)) {
        if (!name) continue;
        if (variableNames.has(name)) throw issue(`产物环境变量 ${name} 重复，请选择不同标识的产物`);
        variableNames.add(name);
      }
      const base: FixedArtifactInput = {
        key: key ?? names.environmentVariable.slice(artifactEnvironmentPrefix.length),
        parameterId,
        ...names,
        artifactDefinitionId,
        kind: definition.kind,
        name: definition.name,
        source,
      };
      if (source === 'CURRENT') {
        bindings.push({
          ...base,
          ...(definition.kind !== 'DOCKER_IMAGE' && {
            relativePath: artifactRelativePath(definition.kind, definition.relative_path)!,
          }),
          ...(definition.kind === 'DOCKER_IMAGE' && {
            imageName: definition.slug,
            buildNodeId: images.find((image) => image.artifactDefinitionId === definition.id)
              ?.buildNodeId,
          }),
        });
        continue;
      }
      if (source === 'UPSTREAM' && trigger?.upstreamArtifactPending === true) {
        bindings.push(base);
        continue;
      }
      const versionId = source === 'RUN_PARAMETER' ? parameters[parameterId] : entry.artifactId;
      const upstream = trigger?.upstreamRunId;
      if (
        source === 'UPSTREAM'
          ? typeof upstream !== 'string' || !isUUID(upstream)
          : typeof versionId !== 'string' || !isUUID(versionId)
      )
        throw issue(
          source === 'UPSTREAM' ? '此入口需要上游成功事件提供产物' : '请选择此产物的一个版本',
        );
      if (
        source === 'UPSTREAM' &&
        !(await db
          .selectFrom('execution_flow_runs')
          .select('id')
          .where('id', '=', upstream as string)
          .where('project_id', '=', projectId)
          .where('status', '=', 'SUCCESS')
          .executeTakeFirst())
      )
        throw issue('上游执行不存在或尚未成功');
      const candidates = db
        .selectFrom('artifacts')
        .selectAll()
        .where('project_id', '=', projectId)
        .where('artifact_definition_id', '=', artifactDefinitionId)
        .where('artifact_kind', '=', definition.kind)
        .where('lifecycle_state', '=', 'ACTIVE')
        .where('pruned_at', 'is', null)
        .where('temporary_root_id', 'is', null)
        .where('archive_deleted_at', 'is', null)
        .orderBy('id');
      let rows =
        source === 'UPSTREAM'
          ? await candidates.where('graph_run_id', '=', upstream as string).execute()
          : await candidates
              .where((eb) =>
                eb.or([
                  eb('id', '=', versionId as string),
                  eb('logical_artifact_id', '=', versionId as string),
                ]),
              )
              .execute();
      const row = rows.find(({ id }) => id === versionId) ?? rows[0];
      if (!row && source !== 'UPSTREAM')
        throw issue(`所选产物「${definition.name}」版本已移除、已清理或不属于当前定义，请重新选择`);
      if (!row?.physical_json || new Set(rows.map((r) => r.logical_artifact_id ?? r.id)).size !== 1)
        throw issue(`未找到「${definition.name}」唯一可验证的产物版本`);
      if (source !== 'UPSTREAM' && row.logical_artifact_id && row.id === versionId)
        rows = await candidates
          .where('logical_artifact_id', '=', row.logical_artifact_id)
          .execute();
      const identity = replicaContent(row);
      const copies = rows.filter(
        (r) => r.id !== row.id && identity && replicaContent(r) === identity,
      );
      if ((source === 'UPSTREAM' || row.id !== versionId) && copies.length !== rows.length - 1)
        throw issue('同一产物版本的实例内容不同，请明确选择实例');
      bindings.push({
        ...base,
        artifactId: row.id,
        sourceRunId: row.graph_run_id ?? undefined,
        sourceCommit: row.source_commit ?? undefined,
        fingerprint: deploymentFingerprint(row),
        sourceServerId: row.server_id ?? undefined,
        ...(copies.length > 0 && {
          replicas: copies.map((r) => ({
            id: r.id,
            fingerprint: deploymentFingerprint(r),
            sourceServerId: r.server_id ?? undefined,
          })),
        }),
      });
    }
    return bindings;
  }

  async verifyPlannedInputs(projectId: string, plan: SimplifiedRunPlan) {
    if (plan.placement.location !== 'TARGET') return;
    for (const [index, input] of (plan.artifactInputs ?? []).entries()) {
      if (!input.artifactId) continue;
      try {
        const rows = await this.artifactInputRows(this.database.db, projectId, input);
        await this.availableInput(rows, plan.placement.target, input.name);
      } catch (err) {
        if (!(err instanceof ConflictException)) throw err;
        throw new ExecutionPlanIssueError(
          {
            code: 'ARTIFACT',
            fieldId: `start.artifacts.${index}`,
            parameterId: input.parameterId,
            message: err.message,
          },
          409,
        );
      }
    }
  }

  private async availableInput(
    rows: Selectable<ArtifactsTable>[],
    target: SshTarget,
    name: string,
  ) {
    const reasons = new Set<string>();
    for (const row of rows) {
      const check = await this.artifacts.checkFlowInput(row, target);
      if (check.status === 'AVAILABLE') return row;
      reasons.add(check.reason ?? check.status);
    }
    throw new ConflictException(
      `产物「${name}」没有可用的已确认实例：${[...reasons].join('；') || '登记已变化'}`,
    );
  }

  private async artifactInputRows(
    db: Kysely<Database>,
    projectId: string,
    input: FixedArtifactInput,
  ) {
    const pins = new Map([
      [input.artifactId!, input.fingerprint!],
      ...(input.replicas ?? []).map((r) => [r.id, r.fingerprint] as const),
    ]);
    const rows = await db
      .selectFrom('artifacts')
      .selectAll()
      .where('id', 'in', [...pins.keys()])
      .where('project_id', '=', projectId)
      .where('artifact_definition_id', '=', input.artifactDefinitionId)
      .where('artifact_kind', '=', input.kind)
      .where('lifecycle_state', '=', 'ACTIVE')
      .where('pruned_at', 'is', null)
      .where('temporary_root_id', 'is', null)
      .where('archive_deleted_at', 'is', null)
      .execute();
    const byId = new Map(rows.map((row) => [row.id, row]));
    const confirmed = [...pins].flatMap(([id, fingerprint]) => {
      const row = byId.get(id);
      return row?.physical_json && deploymentFingerprint(row) === fingerprint ? [row] : [];
    });
    if (!confirmed.length)
      throw new ConflictException(`产物输入 ${input.key} 已变化，请重新选择产物版本`);
    return confirmed;
  }

  private async artifactEnvironment(
    plan: SimplifiedRunPlan,
    workspace: Awaited<ReturnType<FlowWorkspaceService['open']>>,
    projectId: string,
    context: TaskExecutionContext,
  ) {
    const variables: Record<string, string> = {};
    if (plan.placement.location !== 'TARGET') return variables;
    const target = plan.placement.target;
    for (const input of plan.artifactInputs ?? []) {
      const variable = input.environmentVariable ?? legacyArtifactEnvironmentVariable(input.key);
      const insert = (value: string) => {
        variables[variable] = value;
        if (input.legacyEnvironmentVariable) variables[input.legacyEnvironmentVariable] = value;
      };
      if (input.source === 'CURRENT') {
        insert(
          input.kind === 'DOCKER_IMAGE'
            ? input.buildNodeId
              ? this.nativeImageReference(workspace.runId, input.buildNodeId)
              : `${input.imageName}:${flowImageTag(workspace.runId)}`
            : input.relativePath === '.'
              ? workspace.path
              : `${workspace.path}/${input.relativePath}`,
        );
        continue;
      }
      if (!input.artifactId || !input.fingerprint)
        throw new ConflictException(`产物输入 ${input.key} 缺少已确认的版本`);
      const rows = await this.artifactInputRows(this.database.db, projectId, input);
      const physical = JSON.parse(rows[0]!.physical_json!) as ArtifactPhysical;
      if (physical.kind !== input.kind) throw new ConflictException('产物实体类型已变化');
      if (physical.kind === 'DOCKER_IMAGE') {
        const row = await this.availableInput(rows, target, input.name);
        const image = await this.physical.materializeFlowImage(
          JSON.parse(row.physical_json!),
          target,
          context.signal,
        );
        insert(image.reference);
        const route = {
          SAME_SERVER: '同服务器',
          CACHED: '目标端缓存',
          REGISTRY: '镜像仓库',
          DIRECT: '服务器直传',
          RELAY: '平台中转',
        }[image.mode];
        context.log(`镜像输入 ${variable} 已就绪（${route}）。\n`, target.id);
      } else {
        insert(
          await this.workspaces.stageArtifactInput(
            workspace,
            target,
            {
              key: input.parameterId
                ? 'A_' +
                  createHash('sha256')
                    .update(input.parameterId)
                    .digest('hex')
                    .slice(0, 32)
                    .toUpperCase()
                : input.key,
              label: variable,
              fingerprint: input.fingerprint,
              fileName: physical.kind === 'FILE' ? (physical.fileName ?? 'artifact') : undefined,
              sha256: physical.sha256,
              sizeBytes: physical.sizeBytes,
              allowsLinks: allowsWorkspaceSnapshotLinks(physical),
            },
            context,
            async (archive) => {
              const row = await this.availableInput(rows, target, input.name);
              return this.physical.stageRemotePathArchive(
                JSON.parse(row.physical_json!),
                target,
                archive,
                '.',
                context.signal,
              );
            },
          ),
        );
      }
    }
    return variables;
  }

  private async freezeVariables(
    projectId: string,
    serviceId: string | undefined,
    set: FrozenEnvironmentSet | undefined,
    entries: NonNullable<SimplifiedStart['variables']>,
    overrides: Record<string, unknown>,
  ): Promise<GraphVariableSnapshot> {
    const base = await this.pipelines.graphVariables(
      projectId,
      serviceId ?? graphUnscopedArtifactService(projectId).id,
      set,
    );
    const variables: Record<string, string> = Object.create(null);
    const secretVariables: Record<string, string> = Object.create(null);
    const secretCredentialNonces: Record<string, string> = Object.create(null);
    for (const { key, value, credentialId } of entries) {
      if (credentialId) {
        secretVariables[key] = credentialId;
        secretCredentialNonces[key] = await this.variableCredentialNonce(credentialId);
      } else {
        variables[key] = this.plainVariable(overrides['var:' + key] ?? value ?? '');
      }
    }
    const keys = new Set(entries.map(({ key }) => key));
    return {
      ...mergeGraphNodeEnvironment(base, { variables, secretVariables, secretCredentialNonces }),
      variableSources: [
        ...base.variableSources.filter(({ key }) => !keys.has(key)),
        ...entries.map(({ key, credentialId }) => ({
          key,
          source: 'NODE' as const,
          isSecret: Boolean(credentialId),
        })),
      ],
    };
  }

  private async freezeOrderedEnvironment(
    projectId: string,
    serviceId: string | undefined,
    entries: ReturnType<typeof simplifiedEnvironmentEntries>,
    inspectFile: (
      sourceId: string,
      path: string,
      field: string,
    ) => Promise<{ pin: GraphEnvironmentFilePin; keys: string[] }>,
  ) {
    let environment = await this.pipelines.graphVariables(
      projectId,
      serviceId ?? graphUnscopedArtifactService(projectId).id,
    );
    const sets = new Map<string, FrozenEnvironmentSet>();
    const files: OrderedGraphEnvironmentFile[] = [];
    const summaries: RunEnvironmentEntry[] = [];
    const fileWriters = new Map<string, OrderedGraphEnvironmentFile>();
    for (const [index, entry] of entries.entries()) {
      if (entry.kind === 'SET') {
        const set =
          sets.get(entry.environmentSetId) ??
          (await resolveEnvironmentSet(this.database.db, projectId, entry.environmentSetId));
        sets.set(set.id, set);
        environment = mergeEnvironmentSet(environment, set);
        for (const key of [...Object.keys(set.variables), ...Object.keys(set.secretVariables)])
          fileWriters.delete(key);
        summaries.push({ kind: 'SET', ...environmentSetSummary(set)! });
      } else if (entry.kind === 'FILE') {
        const { pin, keys } = await inspectFile(
          entry.sourceId,
          entry.path,
          `start.environmentEntries.${index}.path`,
        );
        const binding: OrderedGraphEnvironmentFile = { ...pin, keys: [] };
        files.push(binding);
        for (const key of keys) {
          fileWriters.set(key, binding);
          delete environment.variables[key];
          delete environment.secretVariables[key];
          if (environment.secretCredentialNonces) delete environment.secretCredentialNonces[key];
        }
        environment.variableSources = graphVariableSources(
          undefined,
          environment.variableSources,
          keys.map((key) => ({ key, source: 'FILE', isSecret: true })),
        );
        summaries.push({ kind: 'FILE', ...pin });
      } else {
        const { key, value, credentialId } = entry;
        const layer = credentialId
          ? {
              variables: {},
              secretVariables: { [key]: credentialId },
              secretCredentialNonces: { [key]: await this.variableCredentialNonce(credentialId) },
            }
          : { variables: { [key]: this.plainVariable(value ?? '') }, secretVariables: {} };
        const isSecret = Boolean(credentialId);
        environment = {
          ...mergeGraphNodeEnvironment(environment, layer),
          variableSources: graphVariableSources(undefined, environment.variableSources, [
            { key, source: 'NODE', isSecret },
          ]),
        };
        fileWriters.delete(key);
        summaries.push({ kind: 'VARIABLE', key, isSecret });
      }
    }
    for (const [key, binding] of fileWriters) binding.keys.push(key);
    return { environment, files, sets: [...sets.values()], entries: summaries };
  }

  private async variableCredentialNonce(credentialId: string) {
    const row = await this.database.db
      .selectFrom('credentials')
      .select('nonce')
      .where('id', '=', credentialId)
      .where('status', '=', 'ACTIVE')
      .where('type', 'in', ['API_KEY', 'API_SECRET', 'CUSTOM_SECRET', 'USERNAME_PASSWORD'])
      .executeTakeFirst();
    if (!row) throw new BadRequestException('流程变量的凭据不可用');
    return row.nonce;
  }

  private plainVariable(value: unknown) {
    if (
      typeof value !== 'string' ||
      value.includes('\0') ||
      value.length > 65536 ||
      redactTaskLog(value) !== value
    )
      throw new BadRequestException('流程变量包含不支持的字符或明文凭据');
    return value;
  }

  private async planRelease(input: {
    projectId: string;
    flow: GraphFlow;
    version: number;
    node: GraphNode;
    release: NonNullable<SimplifiedStart['release']>;
    projectWorkspace: string;
    environment: GraphVariableSnapshot;
    environmentFiles?: OrderedGraphEnvironmentFile[];
    targets: DeploymentSelection;
    batch?: SimplifiedBatchInputs;
    sources: SimplifiedRunPlan['sources'];
    artifactId?: string;
    automation?: GraphAutomation;
    finish: SimplifiedFinish;
  }): Promise<FixedRelease> {
    const {
      projectId,
      flow,
      version,
      node,
      release,
      projectWorkspace,
      environment,
      environmentFiles,
      targets,
      batch,
      sources,
      artifactId,
      automation,
      finish,
    } = input;
    const serviceId = release.serviceId!;
    const deployPath = `${projectWorkspace}/.deployments/${serviceId}`;
    const environmentId = graphDeliveryEnvironment(projectId).id;
    const resolveArtifact = (id: string) =>
      this.pipelines.deliveryArtifactBuild(
        projectId,
        serviceId,
        environmentId,
        [id],
        undefined,
        release.artifactDefinitionId,
      );
    const historical = artifactId
      ? await (batch
          ? (batch.releaseArtifact ??= resolveArtifact(artifactId))
          : resolveArtifact(artifactId))
      : undefined;
    const method = node.deploy?.method ?? 'FILE';
    const usesHistoricalArtifact =
      Boolean(artifactId) ||
      release.useUpstreamArtifact ||
      release.artifactSource === 'RUN_PARAMETER';
    const images =
      method === 'COMPOSE' && !usesHistoricalArtifact
        ? simplifiedReleaseImages(finish, release)
        : [];
    const image = images.length === 1 ? images[0] : undefined;
    const pathArtifactDefinitionId =
      method === 'FILE' && !usesHistoricalArtifact ? release.pathArtifactDefinitionId : undefined;
    if (
      pathArtifactDefinitionId &&
      !finish.pathArtifactDefinitionIds?.includes(pathArtifactDefinitionId)
    )
      throw new BadRequestException('本次文件发布需要选择结束节点登记的产物');
    const artifactDefinitionId = usesHistoricalArtifact
      ? release.artifactDefinitionId
      : method === 'FILE'
        ? (pathArtifactDefinitionId ?? finish.workspaceDefinitionId)
        : image?.artifactDefinitionId;
    if (artifactDefinitionId) {
      const named = await assertArtifactDefinitionService(
        this.database.db,
        projectId,
        artifactDefinitionId,
        serviceId,
      );
      if ((named.kind === 'DOCKER_IMAGE') !== (method === 'COMPOSE'))
        throw new ExecutionPlanIssueError({
          code: 'ARTIFACT',
          fieldId: 'artifact',
          parameterId: 'artifactId',
          message: '所选产物定义与部署方式不匹配',
          flowId: flow.id,
          serviceId,
        });
    }
    const path = normalizeRelativePath((release as HistoricalSimplifiedRelease).contentPath || '.');
    const compose =
      release.compose?.sourceId && sources.find(({ id }) => id === release.compose!.sourceId);
    if (artifactId && release.compose && !compose)
      throw new BadRequestException('历史镜像只能使用归档配置或已确认的仓库 Compose 文件');
    const firstComposeDefinitionId = images[0]?.composeArtifactDefinitionId;
    const commonComposeDefinitionId =
      firstComposeDefinitionId &&
      images.every(
        ({ composeArtifactDefinitionId }) =>
          composeArtifactDefinitionId === firstComposeDefinitionId,
      )
        ? firstComposeDefinitionId
        : undefined;
    const composeArtifactDefinitionId =
      method === 'COMPOSE' && !usesHistoricalArtifact && !release.compose
        ? (release.composeArtifactDefinitionId ?? commonComposeDefinitionId)
        : undefined;
    if (composeArtifactDefinitionId)
      await assertArtifactDefinitionService(
        this.database.db,
        projectId,
        composeArtifactDefinitionId,
        serviceId,
      );
    const definition = Object.assign(new PipelineDefinitionDto(), {
      repositoryId:
        historical?.definition.repositoryId ??
        sources[0]?.source.repositoryId ??
        unversionedArtifactRepository,
      artifactType: method === 'FILE' ? 'FILE' : 'DOCKER_IMAGE',
      ...(method === 'COMPOSE' && {
        registryId: historical?.definition.registryId ?? image?.registryId,
      }),
      deployPath,
      ...(node.deploy && {
        startCommand: node.deploy.startCommand,
        stopCommand: node.deploy.stopCommand,
        healthCheckCommand: node.deploy.healthCheckCommand,
        composeFilePath: node.deploy.composeFilePath,
      }),
    });
    const profile: DeliveryExecutionProfile = {
      ...(await deliveryExecutionProfile(
        projectId,
        serviceId,
        flow.id + ':' + node.id,
        version,
        node.name,
        definition,
        Object.keys(node.deploy ?? {}),
      )),
      graphVariables: environment,
      ...(environmentFiles?.length && { graphReleaseEnvironmentFiles: environmentFiles }),
      ...(artifactDefinitionId && { artifactDefinitionId }),
      delivery:
        method === 'FILE'
          ? { method, artifactPath: path }
          : {
              method,
              ...(images.length > 1 && {
                imageBindings: Object.fromEntries(
                  images.map(({ id, name }) => [simplifiedComposeImageVariable(id), name]),
                ),
              }),
              composeSource: compose
                ? {
                    kind: 'REPOSITORY_FILE',
                    repositoryId: compose.source.repositoryId,
                    commitSha: compose.source.commitSha,
                    path: release.compose!.path,
                  }
                : { kind: 'ARTIFACT' },
            },
    };
    if (node.type === 'ROLLBACK_ARTIFACT') profile.delivery!.rollback = 'CURRENT';
    const selection = { ...targets, environmentId };
    const upcoming = await this.pipelines.previewArtifactDeployPlan(
      profile.id,
      {
        ...selection,
        commitSha:
          sources[0]?.source.commitSha ?? historical?.commitSha ?? unversionedArtifactCommit,
      },
      profile,
      automation,
    );
    const known = artifactId
      ? await this.pipelines.previewArtifactDeploy(
          profile.id,
          { ...selection, artifactIds: [artifactId] },
          profile,
          automation,
        )
      : undefined;
    const artifactSource = method === 'FILE' ? known?.artifactDetails[0] : undefined;
    const sourceServerId = artifactSource?.sourceServerId ?? undefined;
    const sourceServer = sourceServerId
      ? await this.database.db
          .selectFrom('servers')
          .select('name')
          .where('id', '=', sourceServerId)
          .executeTakeFirst()
      : undefined;
    const artifactTransfer: FixedRelease['artifactTransfer'] = artifactSource && {
      sourceServerId,
      sourceServerName: sourceServer?.name,
      mode:
        artifactSource.storageType === 'REMOTE_FILE' && sourceServerId
          ? upcoming.serverIds.includes(sourceServerId)
            ? 'SAME_SERVER'
            : 'DIRECT_OR_MANAGER'
          : 'MANAGER',
    };
    return {
      nodeId: node.id,
      serviceId,
      targets,
      serverIds: upcoming.serverIds,
      artifactId,
      artifactTransfer,
      knownHash: known?.configurationHash,
      planHash: upcoming.configurationHash,
      path,
      method,
      ...(pathArtifactDefinitionId && { pathArtifactDefinitionId }),
      image: image && { id: image.id, name: image.name },
      ...(images.length > 1 && { images: images.map(({ id, name }) => ({ id, name })) }),
      profile,
      workspaceComposePath:
        method === 'COMPOSE' && !artifactId && !compose
          ? (release.compose?.path ?? image?.composePath)
          : undefined,
      ...(composeArtifactDefinitionId && { composeArtifactDefinitionId }),
      rollbackBaseline: upcoming.rollbackBaseline,
      requireApproval: upcoming.requireApproval,
      requireCodeReview: upcoming.requireCodeReview,
    };
  }

  async confirm(tx: Transaction<Database>, plan: SimplifiedRunPlan, projectId: string) {
    assertSingleReleaseServer(plan);
    if (plan.placement.location === 'TARGET') {
      await this.confirmSshTarget(tx, plan.placement.target);
      if (plan.buildSelection)
        await confirmDeploymentMembers(tx, plan.buildSelection, [plan.placement.target.id]);
    }
    if (plan.release)
      await confirmDeploymentMembers(tx, plan.release.targets, plan.release.serverIds);
    if (plan.release?.profile.artifactDefinitionId)
      await assertArtifactDefinitionService(
        tx,
        projectId,
        plan.release.profile.artifactDefinitionId,
        plan.release.serviceId,
      );
    if (plan.release?.composeArtifactDefinitionId)
      await assertArtifactDefinitionService(
        tx,
        projectId,
        plan.release.composeArtifactDefinitionId,
        plan.release.serviceId,
      );
    if (plan.workspaceSource)
      await this.artifacts.confirmHistoricalWorkspace(tx, projectId, plan.workspaceSource);
    for (const entry of plan.artifactInputs ?? []) {
      const current = plan.serviceId
        ? await assertArtifactDefinitionService(
            tx,
            projectId,
            entry.artifactDefinitionId,
            plan.serviceId,
          )
        : await requireArtifactDefinition(tx, projectId, entry.artifactDefinitionId);
      if (
        current.kind !== entry.kind ||
        (entry.environmentVariable &&
          entry.environmentVariable !== artifactEnvironmentVariable(current.slug)) ||
        (entry.source === 'CURRENT' &&
          (entry.kind === 'DOCKER_IMAGE'
            ? entry.imageName !== current.slug
            : entry.relativePath !== artifactRelativePath(current.kind, current.relative_path)))
      )
        throw new ConflictException(`产物输入 ${entry.key} 的定义已变更，请重新预览`);
      if (entry.artifactId) await this.artifactInputRows(tx, projectId, entry);
    }
    for (const { push } of plan.imageOutputs ?? []) {
      if (
        push &&
        !(await tx
          .selectFrom('registries')
          .select('id')
          .where('id', '=', push.registryId)
          .where('registry_url', '=', push.registryUrl)
          .executeTakeFirst())
      )
        throw new ConflictException('镜像推送仓库已变更，请重新预览');
    }
    const readings = new Map(
      [...(plan.pathArtifacts ?? []), ...Object.values(plan.composeArtifacts ?? {})].map(
        (entry) => [entry.id, entry],
      ),
    );
    if (plan.finish.workspaceDefinitionId && plan.workspaceArtifactRelativePath)
      readings.set(plan.finish.workspaceDefinitionId, {
        id: plan.finish.workspaceDefinitionId,
        name: plan.workspaceArtifactName!,
        kind: 'DIRECTORY',
        relativePath: plan.workspaceArtifactRelativePath,
      });
    for (const expected of readings.values()) {
      const actual = await this.pathArtifact(tx, projectId, expected.id);
      if (
        actual.kind !== expected.kind ||
        actual.name !== expected.name ||
        actual.relativePath !== expected.relativePath
      )
        throw new ConflictException('已确认的产物路径发生变化，请重新预览');
    }
  }

  async task(
    run: FlowRunIdentity,
    row: NodeRunIdentity,
    node: GraphNode,
    plan: SimplifiedRunPlan,
    stage: SimplifiedActionPayload['stage'],
    priorWorkspacePath?: string,
    snapshot?: SimplifiedSnapshotRequest,
  ): Promise<CreateTaskInput> {
    const target = plan.placement.location === 'TARGET' ? plan.placement.target : undefined;
    const timeout =
      stage === 'SNAPSHOT' ? 600 : (node.build?.timeout ?? node.shell?.timeout ?? 1200);
    const payload: CreateTaskInput['payload'] = {
      simplifiedAction: {
        projectId: run.project_id,
        runId: run.id,
        nodeId: node.id,
        node,
        plan,
        stage,
        priorWorkspacePath,
        snapshot,
      },
      targets: target ? [target] : [],
      steps: [],
      strategy: 'SEQUENTIAL',
      maxParallel: 1,
      failurePolicy: 'STOP',
      timeout,
    };
    const serviceId = plan.serviceId ?? graphUnscopedArtifactService(run.project_id).id;
    const environmentId = graphDeliveryEnvironment(run.project_id).id;
    const task: CreateTaskInput = {
      type: 'GRAPH_MODULE',
      name: node.name + (stage === 'SNAPSHOT' ? ' · 固化交付' : ''),
      idempotencyKey: 'execution-flow:' + row.id + (stage === 'SNAPSHOT' ? ':snapshot' : ''),
      payload,
      scope: {
        projectId: run.project_id,
        serviceId: stage === 'SNAPSHOT' ? serviceId : plan.serviceId,
        environmentId,
      },
    };
    if (stage !== 'SNAPSHOT') return task;
    const actualSources = plan.workspaceSource
      ? plan.workspaceSource.sources.map(({ checkoutPath, ...source }) => ({
          ...source,
          path: checkoutPath,
        }))
      : (snapshot?.checkoutCompleted ? plan.sources : []).map(({ source, directory }) => ({
          repositoryId: source.repositoryId,
          commitSha: source.commitSha,
          ref: source.ref,
          path: directory,
        }));
    const source = actualSources[0];
    const commitSha = source?.commitSha ?? unversionedArtifactCommit;
    const definition = Object.assign(new PipelineDefinitionDto(), {
      repositoryId: source?.repositoryId ?? unversionedArtifactRepository,
      buildLocation: plan.placement.location,
      artifactType: 'FILE',
    });
    const profile = await deliveryExecutionProfile(
      run.project_id,
      serviceId,
      run.id,
      run.version,
      task.name,
      definition,
      [],
    );
    const pipeline: PipelineSnapshot = {
      graph: { runId: run.id, rootRunId: run.id, nodeRunId: row.id },
      artifactSources: actualSources,
      runId: randomUUID(),
      pipelineId: profile.id,
      pipelineVersionId: profile.versionId,
      projectId: run.project_id,
      serviceId,
      environmentId,
      commitSha,
      mode: 'BUILD_ONLY',
      definition,
      repository: { url: '', credentialId: null },
      variables: {},
      secretVariables: {},
    };
    return {
      ...task,
      registrationProfile: profile,
      pipelineRun: {
        id: pipeline.runId,
        pipelineId: profile.id,
        pipelineVersionId: profile.versionId,
        gitRef: commitSha,
        commitSha,
        buildLocation: definition.buildLocation,
        artifactType: 'FILE',
      },
      payload: { ...payload, pipeline },
    };
  }

  private async confirmSshTarget(tx: Transaction<Database>, target: SshTarget) {
    const [current] = await this.servers
      .snapshot([target.id], tx, 'SSH')
      .catch((error: unknown) => {
        if (!(error instanceof BadRequestException)) throw error;
        throw new ConflictException('执行服务器或 SSH 凭据已不可用，请重新预览');
      });
    if (
      !current ||
      current.host !== target.host ||
      current.port !== target.port ||
      current.username !== target.username ||
      current.name !== target.name ||
      current.credentialId !== target.credentialId ||
      (current.dockerSocketPath ?? '/var/run/docker.sock') !==
        (target.dockerSocketPath ?? '/var/run/docker.sock') ||
      current.hostKeyFingerprint !== target.hostKeyFingerprint ||
      (target.credentialNonce !== undefined && current.credentialNonce !== target.credentialNonce)
    )
      throw new ConflictException('构建服务器的 SSH 配置发生变化，请重新预览');
  }

  async verifyTask(run: FlowRunIdentity, plan: SimplifiedRunPlan, tx: Transaction<Database>) {
    if (plan.placement.location === 'TARGET') {
      const target = plan.placement.target;
      await this.confirmSshTarget(tx, target);
      if (plan.automation) await assertAutomaticTargets(tx, [target]);
    }
    if (plan.automation)
      await assertGraphAutomation(tx, run.project_id, run.created_by, plan.automation);
  }

  async execute(task: TaskRecord, context: TaskExecutionContext): Promise<Facts> {
    const placement = task.payload.simplifiedAction!.plan.placement;
    const target =
      placement.location === 'TARGET' ? await context.startTarget(placement.target.id) : undefined;
    try {
      const result = await this.executeAction(task, context);
      if (target) await context.finishTarget(target, 'SUCCESS', 0);
      return result;
    } catch (error) {
      if (
        target &&
        !context.signal.aborted &&
        !(error instanceof SshExecutionError && error.kind === 'NEEDS_ATTENTION')
      ) {
        await context.finishTarget(
          target,
          error instanceof SshExecutionError ? error.kind : 'FAILED',
          null,
          '工作区动作失败，详见任务日志',
        );
      }
      throw error;
    }
  }

  private async executeAction(task: TaskRecord, context: TaskExecutionContext): Promise<Facts> {
    const { runId, projectId, node, stage, plan, priorWorkspacePath, snapshot } =
      task.payload.simplifiedAction!;
    if (plan.placement.location !== 'TARGET')
      throw new ConflictException('请选择目标服务器并重新发布执行流');
    assertSingleReleaseServer(plan);
    const requiresWorkspace =
      stage !== 'SNAPSHOT' ||
      snapshot?.workspace ||
      Boolean(snapshot?.pathArtifactDefinitionIds?.length) ||
      Boolean(priorWorkspacePath) ||
      plan.finish.images?.some(
        (image) =>
          Boolean(image.composePath || image.composeArtifactDefinitionId) &&
          snapshot?.imageIds.includes(image.id),
      ) ||
      (releaseImageEntries(plan.release).some(({ id }) => snapshot?.imageIds.includes(id)) &&
        Boolean(plan.release?.workspaceComposePath || plan.release?.composeArtifactDefinitionId));
    if (!requiresWorkspace && snapshot) {
      await this.capture(this.captureSession(task, context, plan), plan, undefined, snapshot);
      return { snapshotReady: true, location: plan.placement.location };
    }
    const workspace = await this.workspaces.open(
      runId,
      plan.placement,
      context.signal,
      priorWorkspacePath,
    );
    if (!priorWorkspacePath) {
      const linked = await this.database.db
        .updateTable('execution_flow_runs')
        .set({ workspace_path: workspace.path })
        .where('id', '=', runId)
        .where((eb) =>
          eb.or([eb('workspace_path', 'is', null), eb('workspace_path', '=', workspace.path)]),
        )
        .returning('id')
        .executeTakeFirst();
      if (!linked) throw new ConflictException('运行的工作区位置已变化');
    }
    const facts: Facts = { workspacePath: workspace.path, location: plan.placement.location };
    if (plan.workspaceSource && stage === 'ACTION') {
      const historical = plan.workspaceSource;
      try {
        const stage = (archive: string, target?: SshTarget) =>
          this.artifacts.stageHistoricalWorkspace(
            projectId,
            historical,
            archive,
            context.signal,
            target,
          );
        await this.workspaces.restore(workspace, historical.fingerprint, context, stage, stage);
      } catch (error) {
        if (context.signal.aborted || error instanceof SshExecutionError) throw error;
        throw new ExecutionPlanIssueError({
          code: 'ARTIFACT',
          fieldId: 'workspaceArtifactId',
          parameterId: 'workspaceArtifactId',
          message: error instanceof Error ? error.message : '无法还原已确认的历史目录',
        });
      }
      facts.workspaceArtifactId = historical.artifactId;
    }
    if (stage === 'SNAPSHOT') {
      if (!snapshot) throw new ConflictException('缺少已确认的留档请求');
      await this.capture(this.captureSession(task, context, plan), plan, workspace.path, snapshot);
      return { ...facts, snapshotReady: true };
    }
    if (node.type === 'CHECKOUT') {
      if (plan.workspaceSource) {
        context.log(
          '历史工作区已准备，跳过 Git 拉取。\n',
          plan.placement.location === 'TARGET' ? plan.placement.target.id : undefined,
        );
        return { ...facts, checkoutSkipped: 'HISTORICAL_WORKSPACE' };
      }
      const actual = await this.workspaces.checkout(
        workspace,
        projectId,
        plan.sources,
        context,
        node.checkout?.fullClone,
      );
      return { ...facts, sources: actual };
    }
    const { values, secrets } = await resolveExecutionVariables(this.credentials, plan.environment);
    const readFile = async (id: string, pin: GraphEnvironmentFilePin) => {
      if (!process.env.VEYOPS_TARGET_GIT_GO_BINARY || plan.placement.location !== 'TARGET')
        return this.metadata.readGraphEnvironmentFile(id, pin);
      const access = plan.sources.find(
        ({ source }) =>
          source.repositoryId === pin.repositoryId && source.commitSha === pin.commitSha,
      )?.source.access;
      const values = await this.workspaces.targetEnvironmentFile(
        id,
        pin,
        access,
        plan.placement.target,
        context.signal,
      );
      if (!values) throw new ConflictException('已确认的仓库环境文件无法取得，请重新预览');
      return values;
    };
    const file = plan.dotenv ? await readFile(projectId, plan.dotenv) : {};
    const sourceCommit =
      plan.sources[0]?.source.commitSha ?? plan.workspaceSource?.sources[0]?.commitSha;
    const environment = {
      values: {
        ...file,
        ...values,
        ...graphTriggerVariables(plan.trigger),
        VEYOPS_FLOW_RUN_ID: runId,
        [flowImageTagVariable]: flowImageTag(runId),
        VEYOPS_PROJECT_ID: projectId,
        ...(plan.serviceId && { VEYOPS_SERVICE_ID: plan.serviceId }),
        ...(sourceCommit && { VEYOPS_GIT_COMMIT_SHA: sourceCommit }),
      },
      secrets: [...secrets, ...Object.values(file).filter(Boolean)],
    };
    if (plan.environmentFiles?.length)
      await resolveOrderedGraphEnvironmentFiles(
        projectId,
        plan.environmentFiles,
        environment,
        readFile,
      );
    Object.assign(
      environment.values,
      await this.artifactEnvironment(plan, workspace, projectId, context),
    );
    const directory = normalizeRelativePath(
      (node.type === 'BUILD' ? node.build?.repoPath : node.shell?.directory) || '.',
    );
    const commands =
      node.type === 'BUILD'
        ? [node.build?.installCommand, node.build?.buildCommand]
        : [node.shell?.command];
    for (const command of commands.filter((value): value is string => Boolean(value?.trim()))) {
      await this.workspaces.command(
        workspace,
        {
          taskId: task.id,
          directory,
          command,
          timeout: task.payload.timeout,
          variables: environment,
          image: node.build?.buildImage,
          automation: plan.automation,
        },
        context,
      );
    }
    const dockerfile = node.type === 'BUILD' && node.build?.dockerfilePath;
    if (dockerfile) {
      const reference = this.nativeImageReference(runId, node.id);
      const path = normalizeRelativePath(dockerfile);
      const target = plan.placement.target;
      const session = this.captureSession(task, context, plan);
      session.secrets.push(...environment.secrets);
      const built = await this.workspaces.buildImage(
        workspace,
        session,
        directory,
        path,
        reference,
        task.payload.timeout,
      );
      const image = await this.physical.describeImage({
        target,
        reference,
        owner: 'MANAGED',
        builderId: plan.automation ? 'manager-webhook' : 'manager',
        signal: context.signal,
      });
      if (image.imageId !== built.Id)
        throw new ConflictException('Docker 构建未返回可验证的镜像 ID');
      return {
        ...facts,
        directory,
        exitCode: 0,
        imageId: image.imageId,
        buildInputs: {
          buildArgs: [],
          contextPath: directory,
          dockerfile: path,
          digest: built.contextDigest,
        },
      };
    }
    return { ...facts, directory, exitCode: 0 };
  }

  private nativeImageReference(runId: string, nodeId?: string) {
    const hex = nodeId && createHash('sha256').update(nodeId).digest('hex');
    const partition = hex
      ? '/' +
        [
          hex.slice(0, 8),
          hex.slice(8, 12),
          '8' + hex.slice(13, 16),
          'a' + hex.slice(17, 20),
          hex.slice(20, 32),
        ].join('-')
      : '';
    return `veyops-build/${runId}${partition}:${unversionedArtifactCommit}-${runId}`;
  }

  private captureSession(
    task: TaskRecord,
    context: TaskExecutionContext,
    plan: SimplifiedRunPlan,
  ): BuildSession {
    return {
      taskId: task.id,
      context,
      variables: {},
      secrets: [],
      snapshot: { ...task.payload.pipeline!, graphAutomation: plan.automation },
    };
  }

  async cleanup(runId: string, plan: SimplifiedRunPlan, path: string) {
    const retained = await this.database.db
      .selectFrom('artifacts')
      .select('id')
      .where('graph_run_id', '=', runId)
      .where('artifact_kind', '=', 'DIRECTORY')
      .where('artifact_type', '=', 'FILE')
      .where('storage_key', '=', path)
      .where('pruned_at', 'is', null)
      .executeTakeFirst();
    if (retained) return false;
    try {
      await this.workspaces.cleanup({ runId, placement: plan.placement, path });
      return true;
    } catch {
      this.logger.warn(`执行流 ${runId} 的工作区清理失败`);
      return false;
    }
  }

  private artifactExclusions(snapshot: PipelineSnapshot, plan: SimplifiedRunPlan) {
    const files = plan.environmentFiles ?? (plan.dotenv ? [plan.dotenv] : []);
    return (snapshot.artifactSources ?? []).flatMap(({ repositoryId, commitSha, path }) =>
      path
        ? files
            .filter((file) => repositoryId === file.repositoryId && commitSha === file.commitSha)
            .map((file) => normalizeRelativePath(path + '/' + file.path))
        : [],
    );
  }

  private async captureNamedPathArtifact(
    session: BuildSession,
    plan: SimplifiedRunPlan,
    workspace: string,
    definition: FixedPathArtifact,
    inspect?: (physical: ArtifactPhysical) => Promise<void>,
  ) {
    const { snapshot, context } = session;
    if (plan.placement.location !== 'TARGET') throw new ConflictException('登记产物需要目标服务器');
    const target = plan.placement.target;
    const runId = snapshot.graph!.runId;
    const itemId = 'path:' + definition.id;
    const { instanceId } = artifactIdentity(snapshot, definition.name, target.id, itemId);
    const existing = await this.artifactRows(this.database.db, runId)
      .where('id', '=', instanceId)
      .executeTakeFirst();
    if (existing) {
      const physical = JSON.parse(existing.physical_json ?? 'null') as ArtifactPhysical | null;
      if (
        !physical ||
        existing.artifact_definition_id !== definition.id ||
        physical.kind !== definition.kind ||
        physical.sourceRelativePath !== definition.relativePath ||
        (await this.physical.verify(physical, target, context.signal)).status !== 'AVAILABLE'
      )
        throw new ConflictException('已登记的产物版本发生变化');
      await inspect?.(physical);
      return { id: instanceId, physical };
    }
    const source = {
      workspace: { runId, placement: plan.placement, path: workspace },
      excludePaths: this.artifactExclusions(snapshot, plan),
      signal: context.signal,
    };
    const physical =
      !plan.finish.workspaceRetention &&
      definition.kind === 'DIRECTORY' &&
      definition.relativePath === '.'
        ? { ...(await this.physical.retainFlowWorkspace(source)), sourceRelativePath: '.' }
        : await this.physical.collectFlowPath({
            ...source,
            kind: definition.kind,
            relativePath: definition.relativePath,
            instanceId,
          });
    await inspect?.(physical);
    const artifact = await this.artifacts.create(
      snapshot,
      {
        name: definition.name,
        artifactDefinitionId: definition.id,
        kind: definition.kind,
        storageType: 'REMOTE_FILE',
        storageKey: physical.path!,
        serverId: target.id,
        checksum: physical.sha256,
        sizeBytes: physical.sizeBytes,
        physical,
      },
      itemId,
    );
    context.log(`产物「${definition.name}」已校验并登记。\n`, target.id);
    return { id: artifact.id, physical };
  }

  private async capture(
    session: BuildSession,
    plan: SimplifiedRunPlan,
    workspace: string | undefined,
    capture: SimplifiedSnapshotRequest,
  ) {
    const { snapshot, context: ctx } = session;
    if (plan.placement.location !== 'TARGET')
      throw new ConflictException('请选择目标服务器并重新发布执行流');
    const target = plan.placement.target;
    if (capture.workspace) {
      if (!workspace) throw new ConflictException('工作区快照缺少实际目录');
      if (plan.finish.workspaceDefinitionId && plan.workspaceArtifactRelativePath)
        await this.captureNamedPathArtifact(session, plan, workspace, {
          id: plan.finish.workspaceDefinitionId,
          kind: 'DIRECTORY',
          name: plan.workspaceArtifactName!,
          relativePath: plan.workspaceArtifactRelativePath,
        });
      else {
        const workspaceSource = {
          workspace: { runId: snapshot.graph!.runId, placement: plan.placement, path: workspace },
          excludePaths: this.artifactExclusions(snapshot, plan),
          signal: ctx.signal,
        };
        const independent = plan.finish.workspaceRetention !== undefined;
        const name = plan.workspaceArtifactName ?? workspaceArtifact;
        const physical = independent
          ? await this.physical.collectFlowPath({
              ...workspaceSource,
              kind: 'DIRECTORY',
              relativePath: '.',
              instanceId: artifactIdentity(snapshot, name, target.id).instanceId,
              fullWorkspace: false,
            })
          : await this.physical.retainFlowWorkspace(workspaceSource);
        await this.artifacts.create(snapshot, {
          name,
          artifactDefinitionId: plan.finish.workspaceDefinitionId,
          kind: 'DIRECTORY',
          storageType: 'REMOTE_FILE',
          storageKey: physical.path!,
          serverId: target.id,
          checksum: physical.sha256,
          sizeBytes: physical.sizeBytes,
          physical,
          persist: !independent && legacyWorkspaceDisposition(plan.finish, true) === 'PERSISTENT',
        });
        ctx.log(
          independent ? '本次发布的临时文件快照已就绪。\n' : '执行目录已校验并登记为产物。\n',
          target.id,
        );
      }
    }
    for (const id of capture.imageIds) {
      const image = plan.finish.images?.find((entry) => entry.id === id);
      if (!image) throw new ConflictException('留档请求引用了未确认的镜像登记项');
      try {
        await this.captureImage(
          session,
          plan,
          image,
          workspace,
          image.buildNodeId && capture.expectedImageIds
            ? capture.expectedImageIds[image.buildNodeId]
            : capture.expectedImageId,
          image.buildNodeId
            ? capture.buildInputs?.[image.buildNodeId]
            : capture.expectedImageId
              ? Object.values(capture.buildInputs ?? {})[0]
              : undefined,
        );
      } catch (error) {
        if (ctx.signal.aborted) throw error;
        const reason = error instanceof Error ? redactTaskLog(error.message) : '无法核对镜像实物';
        throw new ConflictException(`镜像「${image.name}」登记失败。${reason}`);
      }
    }
    for (const id of capture.pathArtifactDefinitionIds ?? []) {
      if (!workspace) throw new ConflictException('产物登记缺少执行目录');
      const definition = plan.pathArtifacts?.find((entry) => entry.id === id);
      if (!definition) throw new ConflictException('留档请求引用了未确认的产物定义');
      await this.captureNamedPathArtifact(session, plan, workspace, definition);
    }
  }

  private async captureImage(
    session: BuildSession,
    plan: SimplifiedRunPlan,
    entry: NonNullable<SimplifiedFinish['images']>[number],
    workspace: string | undefined,
    expectedImageId?: string,
    buildInputs?: import('../image-rebuilds/build-source').BuildInputs,
  ) {
    const { snapshot, context: ctx } = session;
    if (plan.placement.location !== 'TARGET')
      throw new ConflictException('请选择目标服务器并重新发布执行流');
    const target = plan.placement.target;
    const runId = snapshot.graph!.runId;
    const identity = artifactIdentity(
      snapshot,
      entry.name,
      entry.source === 'REGISTRY' ? undefined : target.id,
      entry.id,
    );
    if (await this.artifacts.requireFlowInstance(identity.instanceId, runId)) return;
    const releaseImage = releaseImageEntries(plan.release).some(({ id }) => id === entry.id);
    const releaseComposePath = releaseImage ? plan.release?.workspaceComposePath : undefined;
    const releaseComposeDefinitionId = releaseImage
      ? plan.release?.composeArtifactDefinitionId
      : undefined;
    const composeDefinitionId =
      releaseComposeDefinitionId ??
      (releaseComposePath ? undefined : entry.composeArtifactDefinitionId);
    const imageBindings =
      releaseComposePath || releaseComposeDefinitionId
        ? plan.release?.profile.delivery?.imageBindings
        : undefined;
    function verifyCompose(yaml?: string) {
      if (!yaml || redactTaskLog(yaml) !== yaml)
        throw new BadRequestException('Compose 文件缺失或包含应使用凭据引用的内容');
      assertGraphCompose(yaml, imageBindings);
      return yaml;
    }
    let composeYaml: string | undefined;
    let composeArtifactId: string | undefined;
    if (composeDefinitionId) {
      const definition = plan.composeArtifacts?.[composeDefinitionId];
      if (definition?.kind !== 'FILE' || !workspace)
        throw new ConflictException('本次运行缺少已确认的 Compose 文件产物');
      const { id } = await this.captureNamedPathArtifact(
        session,
        plan,
        workspace,
        definition,
        async (physical) => {
          const bytes = await this.physical.readRetainedFile(physical, ctx.signal);
          let text: string;
          try {
            text = new TextDecoder('utf-8', { fatal: true, ignoreBOM: true }).decode(bytes);
          } catch {
            throw new BadRequestException('Compose 文件需要使用有效的 UTF-8 编码');
          }
          composeYaml = verifyCompose(text);
        },
      );
      composeArtifactId = id;
    } else {
      const composePath = releaseComposePath ?? entry.composePath;
      if (composePath)
        composeYaml = verifyCompose(
          workspace &&
            (await this.builds.flowComposeSnapshot(session, workspace, composePath, target)),
        );
    }
    if (entry.source === 'REGISTRY') {
      const reference = entry.reference!;
      const digest = reference.match(/@(sha256:[a-f0-9]{64})$/)?.[1];
      if (!digest) throw new BadRequestException('Registry 镜像需要使用固定 Digest');
      const physical: ArtifactPhysical = {
        kind: 'DOCKER_IMAGE',
        location: 'REGISTRY',
        owner: 'EXTERNAL',
        registryId: entry.registryId,
        imageReference: reference,
        digest,
      };
      if ((await this.physical.verify(physical, undefined, ctx.signal)).status !== 'AVAILABLE')
        throw new ConflictException('Registry 无法验证指定的镜像 Digest');
      const registrySnapshot = {
        ...snapshot,
        definition: { ...snapshot.definition, registryId: entry.registryId },
      };
      await this.artifacts.create(
        registrySnapshot,
        {
          name: entry.name,
          artifactDefinitionId: entry.artifactDefinitionId,
          kind: 'DOCKER_IMAGE',
          storageType: 'REGISTRY_IMAGE',
          storageKey: reference,
          imageReference: reference,
          imageDigest: digest,
          physical,
          composeArtifactId,
          composeYaml,
        },
        entry.id,
      );
      return;
    }
    const reference = `${entry.name}:${flowImageTag(runId)}`;
    if (entry.source === 'BUILT_IN' && !expectedImageId)
      throw new ConflictException('本次未取得内置 Docker 构建的镜像 ID');
    let image = await this.physical.describeFlowImage(
      reference,
      plan.automation ? 'manager-webhook' : 'manager',
      target,
      ctx.signal,
      entry.source === 'BUILT_IN'
        ? {
            reference: this.nativeImageReference(runId, entry.buildNodeId),
            id: expectedImageId!,
          }
        : undefined,
    );
    const push = plan.imageOutputs?.find((output) => output.id === entry.id)?.push;
    if (push) {
      image = await this.physical.pushFlowImage(
        image,
        target,
        { ...push, tag: flowImageTag(runId) },
        ctx.signal,
      );
      ctx.log(`镜像 ${entry.name} 已推送并校验仓库摘要。\n`, target.id);
    }
    await this.artifacts.create(
      snapshot,
      {
        name: entry.name,
        artifactDefinitionId: entry.artifactDefinitionId,
        kind: 'DOCKER_IMAGE',
        buildInputs: entry.source === 'BUILT_IN' ? buildInputs : undefined,
        storageType: 'REMOTE_IMAGE',
        storageKey: image.imageReference!,
        imageReference: image.imageReference,
        imageId: image.imageId,
        serverId: target.id,
        physical: image,
        composeArtifactId,
        composeYaml,
      },
      entry.id,
    );
    ctx.log(`镜像 ${reference} 已校验并登记。\n`, target.id);
  }

  private artifactRows(db: Kysely<Database>, runId: string, includeInactive = false) {
    return db
      .selectFrom('artifacts')
      .selectAll()
      .where('graph_run_id', '=', runId)
      .$if(!includeInactive, (query) => query.where('lifecycle_state', '=', 'ACTIVE'));
  }

  async snapshotArtifacts(db: Kysely<Database>, runId: string, includeInactive = false) {
    return this.artifactRows(db, runId, includeInactive)
      .leftJoin('project_artifact_definitions as definition', (join) =>
        join
          .onRef('definition.id', '=', 'artifacts.artifact_definition_id')
          .onRef('definition.project_id', '=', 'artifacts.project_id'),
      )
      .clearSelect()
      .selectAll('artifacts')
      .select('definition.name as artifactDisplayName')
      .orderBy('artifact_name')
      .execute();
  }

  private async releaseArtifacts(db: Kysely<Database>, runId: string, release: FixedRelease) {
    const names =
      release.method === 'FILE'
        ? [workspaceArtifact]
        : releaseImageEntries(release).map(({ name }) => name);
    return release.artifactId
      ? db
          .selectFrom('artifacts')
          .selectAll()
          .where('id', '=', release.artifactId)
          .where('project_id', '=', release.profile.projectId)
          .where(
            artifactServiceScope(
              'artifacts',
              release.serviceId,
              release.profile.artifactDefinitionId,
            ),
          )
          .where('temporary_root_id', 'is', null)
          .where('lifecycle_state', '=', 'ACTIVE')
          .execute()
      : !names.length
        ? []
        : this.artifactRows(db, runId)
            .where('artifact_type', '=', release.method === 'FILE' ? 'FILE' : 'DOCKER_IMAGE')
            .where(
              artifactServiceScope(
                'artifacts',
                release.serviceId,
                release.profile.artifactDefinitionId,
              ),
            )
            .$if(!release.profile.artifactDefinitionId, (query) =>
              query
                .where('artifact_name', 'in', names)
                .$if(release.method === 'FILE', (files) =>
                  files.where('artifact_definition_id', 'is', null),
                ),
            )
            .orderBy('artifact_name')
            .execute();
  }

  async releaseScope(
    db: Kysely<Database>,
    runId: string,
    release: FixedRelease,
  ): Promise<Extract<GraphGateScope, { kind: 'RELEASE' }>> {
    const artifacts = await this.releaseArtifacts(db, runId, release);
    const expected =
      release.artifactId || release.method === 'FILE' ? 1 : releaseImageEntries(release).length;
    if (!expected || artifacts.length !== expected)
      throw new ConflictException('当前发布缺少已确认的交付产物');
    return {
      kind: 'RELEASE',
      releaseNodeId: release.nodeId,
      serviceId: release.serviceId,
      artifactIds: artifacts.map(({ id }) => id),
      artifactFingerprints: artifacts.map(deploymentFingerprint),
      serverIds: [...release.serverIds].sort(),
      rollbackBaseline: release.rollbackBaseline,
    };
  }

  async deploy(
    run: FlowRunIdentity,
    row: NodeRunIdentity,
    plan: SimplifiedRunPlan,
    afterInsert: (tx: Transaction<Database>, id: string) => Promise<void>,
  ) {
    const release = plan.release!;
    assertSingleReleaseServer(plan);
    const scope = await this.releaseScope(this.database.db, run.id, release);
    const profile = { ...release.profile, artifactRootRunId: run.id };
    const input = {
      ...release.targets,
      environmentId: graphDeliveryEnvironment(run.project_id).id,
      artifactIds: scope.artifactIds,
    };
    const checked = await this.pipelines.previewArtifactDeploy(
      profile.id,
      input,
      profile,
      plan.automation,
    );
    if (
      !sameIds(checked.serverIds, release.serverIds) ||
      (release.knownHash && checked.configurationHash !== release.knownHash)
    )
      throw new ConflictException('发布目标或已确认的交付实物发生变化，请重新预览');
    const gates = await this.database.db
      .selectFrom('execution_node_runs')
      .select(['node_id', 'node_type', 'output_json'])
      .where('run_id', '=', run.id)
      .where('status', '=', 'SUCCESS')
      .where('node_type', 'in', ['APPROVAL', 'SOURCE_REVIEW'])
      .execute();
    const approved = gates.flatMap(({ node_id, node_type, output_json }) => {
      const decision = JSON.parse(output_json ?? '{}') as GraphGateDecision;
      if (
        decision.decision !== 'APPROVE' ||
        !decision.actorId ||
        !decision.scopeHash ||
        !decision.scope ||
        decision.scopeHash !==
          graphGateHash(run.id, node_id, run.configuration_hash, decision.scope)
      )
        return [];
      if (
        node_type === 'APPROVAL' &&
        decision.scopeHash !== graphGateHash(run.id, node_id, run.configuration_hash, scope)
      )
        return [];
      return [
        { type: node_type, nodeId: node_id, actorId: decision.actorId, hash: decision.scopeHash },
      ];
    });
    const approval = approved.find(({ type }) => type === 'APPROVAL');
    const review = approved.find(({ type }) => type === 'SOURCE_REVIEW');
    const hasApproval = gates.some(({ node_type }) => node_type === 'APPROVAL');
    if ((release.requireApproval || release.rollbackBaseline || hasApproval) && !approval)
      throw new ConflictException('发布或回滚需要有效的产物审批');
    if (release.requireCodeReview && !review) throw new ConflictException('发布需要有效的源码审核');
    await this.pipelines.deployArtifact(
      profile.id,
      {
        ...input,
        confirmed: true,
        expectedServerIds: release.serverIds,
        expectedConfigurationHash: checked.configurationHash,
      },
      run.created_by,
      {
        idempotencyKey: 'execution-flow:' + row.id,
        profile,
        graphAutomation: plan.automation,
        expectedPlanHash: release.planHash,
        rollbackExpected: release.rollbackBaseline,
        graphGate: { runId: run.id, nodeId: row.node_id, approval, review },
        afterInsert,
      },
    );
  }
}
