import {
  BadRequestException,
  ConflictException,
  ForbiddenException,
  Injectable,
  NotFoundException,
  OnModuleInit,
} from '@nestjs/common';
import { nativeBuildArgs, nativeBuildArgsBinary } from './go-build-args';
import { randomUUID } from 'node:crypto';
import { DatabaseService } from '../../core/database/database.service';
import { buildPreparedImage } from '../../infrastructure/docker/build-image';
import { DockerResources } from '../../infrastructure/docker/resources';
import {
  enginePlatform,
  inspectImage,
  inspectedPlatform,
  registryClientConfig,
  supportsPlatform,
} from '../../infrastructure/docker/images';
import {
  type DockerEngine,
  withLocalEngine,
  managerEngineSocket,
} from '../../infrastructure/docker/engine';
import { SshService, type SshTarget } from '../../infrastructure/ssh/ssh.service';
import { BuildsService, type BuildSession } from '../builds/builds.service';
import { ArtifactsService } from '../artifacts/artifacts.service';
import { ArtifactPhysicalService } from '../artifacts/artifact-physical.service';
import { requireArtifactDefinition } from '../artifacts/artifact-definitions.service';
import { ServersService } from '../servers/servers.service';
import { RegistriesService } from '../registries/registries.service';
import { CredentialsService } from '../credentials/credentials.service';
import { RepositoryMetadataService } from '../projects/repository-metadata.service';
import { requireProject, lockProjectGraph } from '../projects/project-guards';
import { PipelineDefinitionDto } from '../pipelines/pipeline.dto';
import { normalizeRelativePath } from '../pipelines/pipeline.validation';
import type { PipelineSnapshot } from '../pipelines/pipeline.types';
import {
  deliveryExecutionProfile,
  graphDeliveryEnvironment,
  graphUnscopedArtifactService,
  ensureGraphDeliveryEnvironment,
  ensureGraphUnscopedArtifactService,
} from '../pipelines/delivery-execution-profile';
import { TaskHandlerRegistry } from '../tasks/task-handler.registry';
import { TasksService } from '../tasks/tasks.service';
import { lockTaskLease, TaskLeaseUnavailableError } from '../tasks/task-lease';
import type { TaskRecord, TaskExecutionContext } from '../tasks/tasks.types';
import { redactTaskLog } from '../tasks/task-log.service';
import { AuditService } from '../audit/audit.service';
import { RebuildOrigins } from './rebuild-origin.service';
import { RebuildContext } from './rebuild-context.service';
import type { BuildRecipe } from './build-source';
import type { RebuildPlan, RebuildRequest } from './image-rebuild.types';
import { buildArgChanges, confirmedBuildArgValues, resolveBuildArgs } from './build-args';

const ttl = 10 * 60_000;
function summary(p: RebuildPlan) {
  return {
    runId: p.runId,
    artifactId: p.artifactId,
    oldImageId: p.oldImageId,
    oldReference: p.oldReference,
    oldDigest: p.oldDigest,
    serverId: p.serverId,
    engineId: p.engineId,
    platform: p.platform,
    mode: p.mode,
    reference: p.reference,
    sources: p.recipe.sources,
    buildArgs: p.recipe.buildArgs ?? [],
    buildArgChanges: p.buildArgChanges ?? [],
    buildArgsRecorded: p.buildArgsRecorded ?? false,
    context: p.recipe.contextPath,
    dockerfile: p.recipe.dockerfile,
    contextSha: p.contextSha,
    bytes: p.bytes,
    workspaceId: p.workspace?.artifactId,
  };
}
@Injectable()
export class ImageRebuilds implements OnModuleInit {
  constructor(
    private readonly db: DatabaseService,
    private readonly origins: RebuildOrigins,
    private readonly contexts: RebuildContext,
    private readonly repositories: RepositoryMetadataService,
    private readonly servers: ServersService,
    private readonly ssh: SshService,
    private readonly tasks: TasksService,
    private readonly handlers: TaskHandlerRegistry,
    private readonly artifacts: ArtifactsService,
    private readonly physical: ArtifactPhysicalService,
    private readonly builds: BuildsService,
    private readonly registries: RegistriesService,
    private readonly credentials: CredentialsService,
    private readonly audit: AuditService,
  ) {}
  onModuleInit() {
    this.handlers.register({
      type: 'IMAGE_REBUILD',
      execute: async (task, ctx) => {
        try {
          await this.run(task, ctx);
        } catch (error) {
          ctx.log(redactTaskLog(error instanceof Error ? error.message : '镜像重建失败') + '\n');
          throw error;
        }
      },
    });
  }
  private async target(id?: string) {
    return id ? (await this.servers.snapshot([id], this.db.db, 'SSH'))[0] : undefined;
  }
  private async engine<T>(
    target: SshTarget | undefined,
    isolated: boolean,
    signal: AbortSignal,
    fn: (e: DockerEngine) => Promise<T>,
  ) {
    if (target) return this.ssh.withDocker(target, { timeout: 1200, signal }, fn);
    return withLocalEngine(
      isolated ? await BuildsService.automaticManagerSocket() : managerEngineSocket(),
      signal,
      fn,
    );
  }
  private async auth(id?: string) {
    if (!id) return;
    const registry = await this.registries.get(id);
    if (!registry.credentialId) return;
    const secret = await this.credentials.decrypt(registry.credentialId);
    if (!secret.username || !secret.password)
      throw new ConflictException('构建使用的 Registry 凭据不可用');
    return {
      credentialId: registry.credentialId,
      address: registry.registryUrl,
      username: secret.username,
      password: secret.password,
    };
  }
  async preview(projectId: string, dto: RebuildRequest, userId: string) {
    await requireProject(this.db.db, projectId);
    const project = await this.db.db
      .selectFrom('projects')
      .select('slug')
      .where('id', '=', projectId)
      .executeTakeFirstOrThrow();
    const original = dto.artifactId ? await this.origins.get(projectId, dto.artifactId) : undefined;
    if (original ? dto.serverId || dto.imageId : !dto.serverId || !dto.imageId)
      throw new BadRequestException('请选择历史产物实例，或服务器上的一个完整镜像 ID');
    const stored = original?.recipe;
    const previous = stored?.buildArgs ?? [];
    const refs = dto.buildArgs ?? previous;
    const binary = nativeBuildArgsBinary();
    const native = binary && (await nativeBuildArgs(binary, projectId, refs, previous, false));
    const pins = native ? native.pins : (await resolveBuildArgs(this.db.db, projectId, refs)).pins;
    const changes = native ? native.changes : buildArgChanges(previous, pins);
    const serverId = original?.row.server_id ?? dto.serverId;
    const target = await this.target(serverId);
    const mode = dto.mode ?? (dto.workspaceId || stored?.workspaceArtifactId ? 'WORKSPACE' : 'GIT');
    const workspaceId =
      dto.workspaceId ?? (mode === 'WORKSPACE' ? stored?.workspaceArtifactId : undefined);
    if (mode === 'GIT' && !stored?.sources.length && !dto.repositoryId)
      throw new ConflictException(
        '缺少构建来源，请关联项目仓库、Git 版本和 Dockerfile，或选择历史工作区',
      );
    const isolated = stored?.isolated ?? original?.physical?.builderId === 'manager-webhook';
    const contextPath = normalizeRelativePath(dto.contextPath ?? stored?.contextPath ?? '.');
    const dockerfile = normalizeRelativePath(dto.dockerfile ?? stored?.dockerfile ?? 'Dockerfile');
    const runId = randomUUID(),
      signal = AbortSignal.timeout(240_000);
    const auth = await this.auth(stored?.registryId);
    const { engineId, platform } = await this.engine(target, isolated, signal, async (engine) => {
      const engineId = (await new DockerResources(engine).info()).ID;
      const platform = await enginePlatform(engine);
      if (
        !engineId ||
        (original?.physical?.engineId &&
          (engineId !== original.physical.engineId ||
            (target && original.physical.hostKeyFingerprint !== target.hostKeyFingerprint)))
      )
        throw new ConflictException('原构建服务器或 Docker 引擎身份已变更');
      const external = dto.imageId ? await inspectImage(engine, dto.imageId) : undefined;
      if (dto.imageId && external?.Id !== dto.imageId)
        throw new ConflictException('外部镜像 ID 在所选服务器上不存在');
      const wanted =
        original?.row.built_image_platform ??
        original?.physical?.platform ??
        (external && inspectedPlatform(external));
      if (wanted && !supportsPlatform(platform, wanted))
        throw new ConflictException('构建服务器与历史镜像的平台不匹配');
      if (auth)
        await registryClientConfig(engine, auth.address, auth).catch(() => {
          throw new ConflictException('构建 Registry 凭据验证失败');
        });
      return { engineId, platform };
    });
    const definitionId = original?.row.artifact_definition_id ?? dto.definitionId;
    const definition = definitionId
      ? await requireArtifactDefinition(this.db.db, projectId, definitionId)
      : undefined;
    if (definition && definition.kind !== 'DOCKER_IMAGE')
      throw new BadRequestException('请选择此项目的镜像产物定义');
    if (!original && !definition)
      throw new BadRequestException('请关联项目的镜像产物定义，供后续部署选择');
    let workspace: RebuildPlan['workspace'];
    const checkouts: RebuildPlan['checkouts'] = [];
    let sources = stored?.sources ?? [];
    if (mode === 'WORKSPACE') {
      if (!workspaceId || dto.revision || dto.repositoryId)
        throw new BadRequestException('历史目录方式须选择一个目录产物，版本由该目录决定');
      workspace = await this.artifacts.planHistoricalWorkspace(projectId, workspaceId);
      sources = workspace.sources.map((s) => ({
        repositoryId: s.repositoryId,
        commitSha: s.commitSha,
        path: s.checkoutPath,
        ref: s.ref,
      }));
    } else {
      if (dto.workspaceId) throw new BadRequestException('源码方式不能同时指定历史目录');
      if (!sources.length)
        sources = [{ repositoryId: dto.repositoryId!, commitSha: '', path: '.' }];
      if (dto.repositoryId && !sources.some((s) => s.repositoryId === dto.repositoryId))
        throw new BadRequestException('指定的仓库不在这次构建来源中');
      if (dto.revision && sources.length > 1 && !dto.repositoryId)
        throw new BadRequestException('请选择要更换版本的仓库');
      for (const source of sources) {
        const change =
          Boolean(dto.revision) && (!dto.repositoryId || source.repositoryId === dto.repositoryId);
        const ref = change ? dto.revision! : source.commitSha;
        if (!ref) throw new BadRequestException('请为手动关联的源码填写分支、Tag 或完整提交 SHA');
        const kind = change ? (dto.revisionType ?? 'COMMIT') : 'COMMIT';
        const pin = await this.repositories.planGraphCheckout(projectId, {
          repositoryId: source.repositoryId,
          mode: kind,
          branch: kind === 'BRANCH' ? ref : undefined,
          tag: kind === 'TAG' ? ref : undefined,
          commitSha: kind === 'COMMIT' ? ref : undefined,
        });
        const path = normalizeRelativePath(source.path || '.');
        if (
          checkouts.some(
            (c) =>
              c.path === path ||
              c.path === '.' ||
              path === '.' ||
              c.path.startsWith(path + '/') ||
              path.startsWith(c.path + '/'),
          )
        )
          throw new ConflictException('历史多仓库缺少可区分的检出目录，请选择历史工作区');
        checkouts.push({ pin, path });
      }
      sources = checkouts.map(({ pin, path }) => ({
        repositoryId: pin.repositoryId,
        commitSha: pin.commitSha,
        ref: pin.ref,
        path,
      }));
    }
    const recipe: BuildRecipe = {
      buildArgs: pins,
      contextPath,
      dockerfile,
      isolated,
      sources,
      registryId: stored?.registryId,
      workspaceRunId: workspace?.runId,
      workspaceArtifactId: workspace?.artifactId,
      credentialRefs: [
        ...new Set(
          checkouts
            .map(({ pin }) => pin.access.credential_id)
            .concat(auth?.credentialId ?? null)
            .filter((id): id is string => Boolean(id)),
        ),
      ],
    };
    const commit = sources[0]?.commitSha ?? '0'.repeat(40);
    const plan: RebuildPlan = {
      buildArgChanges: changes,
      buildArgsRecorded: stored?.buildArgs !== undefined,
      runId,
      projectId,
      projectSlug: project.slug,
      serviceId: original?.row.service_id ?? graphUnscopedArtifactService(projectId).id,
      artifactId: dto.artifactId,
      oldImageId: original?.oldImageId ?? dto.imageId,
      oldReference: original?.row.storage_key,
      oldDigest:
        original?.row.storage_type === 'REGISTRY_IMAGE'
          ? (original.row.image_digest ?? undefined)
          : original?.physical?.publishedImage?.digest,
      definitionId,
      name: definition?.slug ?? original?.row.artifact_name ?? undefined,
      serverId,
      engineId,
      platform,
      mode,
      recipe,
      checkouts,
      workspace,
      contextSha: '',
      sourceDigest: '',
      bytes: 0,
      reference: 'veyops-build/' + projectId + ':' + commit + '-' + runId,
    };
    const preview = await this.contexts.use(plan, signal, async (prepared) => ({
      sha: prepared.tarDigest,
      digest: prepared.sourceDigest,
      bytes: prepared.bytes,
    }));
    const changed =
      stored &&
      (sources.length !== stored.sources.length ||
        sources.some(
          (s) =>
            !stored.sources.some(
              (old) =>
                old.repositoryId === s.repositoryId &&
                old.commitSha === s.commitSha &&
                (old.path || '.') === (s.path || '.'),
            ),
        ));
    if (
      stored?.digest &&
      !changed &&
      contextPath === stored.contextPath &&
      dockerfile === stored.dockerfile &&
      preview.digest !== stored.digest
    )
      throw new ConflictException(
        '当前上下文与当时构建的文件不同，可能缺少生成文件。请选择与该构建匹配的历史目录',
      );
    Object.assign(plan, {
      contextSha: preview.sha,
      sourceDigest: preview.digest,
      bytes: preview.bytes,
    });
    plan.recipe.digest = preview.digest;
    const expiresAt = Date.now() + ttl;
    await this.db.db
      .deleteFrom('image_rebuild_previews')
      .where('expires_at', '<', Date.now())
      .execute();
    await this.db.db
      .insertInto('image_rebuild_previews')
      .values({
        id: runId,
        project_id: projectId,
        user_id: userId,
        plan_json: JSON.stringify(plan),
        expires_at: expiresAt,
      })
      .execute();
    return { id: runId, expiresAt, ...summary(plan) };
  }
  async submit(project: string, id: string, user: string, acceptBuildArgChanges = false) {
    return this.db.db.transaction().execute(async (tx) => {
      await lockProjectGraph(tx);
      await requireProject(tx, project);
      const row = await tx
        .selectFrom('image_rebuild_previews')
        .selectAll()
        .where('id', '=', id)
        .where('project_id', '=', project)
        .executeTakeFirst();
      if (!row) throw new NotFoundException('重建预览不存在或已过期');
      if (row.user_id !== user) throw new ForbiddenException('请使用本人创建的预览');
      if (row.task_id) return { taskId: row.task_id };
      if (Number(row.expires_at) <= Date.now()) throw new ConflictException('重建预览已过期');
      const p: RebuildPlan = JSON.parse(row.plan_json);
      if (p.buildArgChanges?.length && !acceptBuildArgChanges)
        throw new ConflictException(
          '请确认本次构建参数变更：' + p.buildArgChanges.map((change) => change.name).join('、'),
        );
      await confirmedBuildArgValues(tx, project, p.recipe.buildArgs ?? []);
      const targets = p.serverId ? await this.servers.snapshot([p.serverId], tx, 'SSH') : [];
      const env = graphDeliveryEnvironment(project);
      await ensureGraphDeliveryEnvironment(tx, project);
      if (p.serviceId === graphUnscopedArtifactService(project).id)
        await ensureGraphUnscopedArtifactService(tx, project);
      const definition = Object.assign(new PipelineDefinitionDto(), {
        artifactType: 'DOCKER_IMAGE' as const,
        buildLocation: p.serverId ? ('TARGET' as const) : ('MANAGER' as const),
        repoPath: p.recipe.contextPath,
        dockerfilePath: p.recipe.dockerfile,
        repositoryId: p.recipe.sources[0]?.repositoryId ?? '00000000-0000-4000-8000-000000000000',
        registryId: p.recipe.registryId,
      });
      const profile = await deliveryExecutionProfile(
        project,
        p.serviceId,
        'image-rebuild',
        1,
        '历史镜像重建',
        definition,
        [],
      );
      const commitSha = p.recipe.sources[0]?.commitSha ?? '0'.repeat(40);
      const snapshot: PipelineSnapshot = {
        projectId: project,
        serviceId: p.serviceId,
        pipelineId: profile.id,
        pipelineVersionId: profile.versionId,
        runId: p.runId,
        environmentId: env.id,
        mode: 'BUILD_ONLY',
        commitSha,
        definition,
        repository: { url: '', credentialId: null },
        artifactSources: p.recipe.sources,
        variables: {},
        secretVariables: {},
      };
      const taskId = await this.tasks.createInTransaction(
        tx,
        {
          type: 'IMAGE_REBUILD',
          name: '重建镜像 ' + (p.name ?? p.oldReference ?? ''),
          scope: { projectId: project, serviceId: p.serviceId, environmentId: env.id },
          registrationProfile: profile,
          pipelineRun: {
            id: p.runId,
            pipelineId: profile.id,
            pipelineVersionId: profile.versionId,
            gitRef: commitSha,
            commitSha,
            artifactType: 'DOCKER_IMAGE',
            buildLocation: definition.buildLocation,
          },
          idempotencyKey: 'image-rebuild:' + id,
          payload: {
            targets,
            pipeline: snapshot,
            imageRebuild: p,
            steps: [],
            timeout: 1200,
            strategy: 'SEQUENTIAL',
            maxParallel: 1,
            failurePolicy: 'STOP',
          },
        },
        user,
      );
      await tx
        .updateTable('image_rebuild_previews')
        .set({ task_id: taskId })
        .where('id', '=', id)
        .execute();
      await this.audit.record(
        user,
        'image.rebuild.start',
        'task',
        taskId,
        { project, source: p.artifactId, oldId: p.oldImageId, runId: id, contextSha: p.contextSha },
        tx,
      );
      return { taskId };
    });
  }
  async run(task: TaskRecord, ctx: TaskExecutionContext) {
    const p = task.payload.imageRebuild,
      snapshot = task.payload.pipeline;
    if (!p || !snapshot || snapshot.runId !== p.runId || snapshot.projectId !== p.projectId)
      throw new ConflictException('重建任务缺少已确认的来源');
    const signal = AbortSignal.any([ctx.signal, AbortSignal.timeout(1200_000)]);
    const target = await this.target(p.serverId),
      expected = task.payload.targets[0];
    if (
      target &&
      (!expected ||
        target.credentialNonce !== expected.credentialNonce ||
        target.hostKeyFingerprint !== expected.hostKeyFingerprint ||
        target.host !== expected.host ||
        target.port !== expected.port ||
        target.username !== expected.username ||
        target.credentialId !== expected.credentialId ||
        target.dockerSocketPath !== expected.dockerSocketPath)
    )
      throw new ConflictException('已确认的服务器连接发生变化，请重新预览');
    const targetRun = target ? await ctx.startTarget(target.id) : undefined;
    try {
      await requireProject(this.db.db, p.projectId);
      const auth = await this.auth(p.recipe.registryId);
      const built = await this.contexts.use(p, signal, async (prepared) => {
        if (prepared.tarDigest !== p.contextSha || prepared.sourceDigest !== p.sourceDigest)
          throw new ConflictException('重建的上下文已变化，请重新预览');
        return this.engine(target, p.recipe.isolated, signal, async (engine) => {
          if (
            (await new DockerResources(engine).info()).ID !== p.engineId ||
            (await enginePlatform(engine)) !== p.platform
          )
            throw new ConflictException('预览后的 Docker 引擎或平台发生变化');
          if (
            !p.artifactId &&
            (!p.oldImageId || (await inspectImage(engine, p.oldImageId))?.Id !== p.oldImageId)
          )
            throw new ConflictException('所选外部镜像已移除');
          if (await inspectImage(engine, p.reference))
            throw new ConflictException('本次独立标签已存在，请核查已有运行');
          if (auth) await registryClientConfig(engine, auth.address, auth);
          ctx.log('构建 ' + p.reference + '，上下文 ' + p.contextSha + '\n', target?.id);
          // Resolve just before handing bytes to the engine. Persist only versioned references.
          const pins = p.recipe.buildArgs ?? [];
          const binary = nativeBuildArgsBinary();
          const buildArgs = binary
            ? ((await nativeBuildArgs(binary, p.projectId, pins, pins, true, signal)).values ?? {})
            : await confirmedBuildArgValues(this.db.db, p.projectId, pins);
          return buildPreparedImage(engine, prepared, {
            buildArgs,
            directory: '.',
            dockerfile: p.recipe.dockerfile,
            reference: p.reference,
            registry: auth,
            log: (text) => ctx.log(text, target?.id),
            secrets: auth ? [auth.username, auth.password] : [],
          });
        });
      });
      if (!supportsPlatform(p.platform, inspectedPlatform(built)))
        throw new ConflictException('本次构建返回的镜像与确认的平台不匹配，登记中止');
      const physical = await this.physical.describeImage({
        target,
        reference: p.reference,
        owner: 'MANAGED',
        builderId: p.recipe.isolated ? 'manager-webhook' : 'manager',
        signal,
      });
      if (physical.engineId !== p.engineId || physical.imageId !== built.Id)
        throw new ConflictException('新镜像标签或引擎已变化，登记中止');
      if (built.RepoDigests?.length)
        physical.repoDigests = built.RepoDigests.filter((ref) => /@sha256:[0-9a-f]{64}$/.test(ref));
      ctx.log('Engine 已返回 ' + built.Id + '，正在登记 ' + p.reference + '\n', target?.id);
      const session: BuildSession = {
        taskId: task.id,
        context: ctx,
        snapshot,
        variables: {},
        secrets: [],
        ...(p.recipe.isolated && {
          webhookDocker: { socket: await BuildsService.automaticManagerSocket() },
        }),
      };
      const archive = target
        ? {}
        : await this.builds.archiveFlowImage(session, built.Id, p.reference, p.runId);
      const parent = p.artifactId ? await this.origins.get(p.projectId, p.artifactId) : undefined;
      const result = await this.artifacts.create(
        snapshot,
        {
          ...archive,
          storageType: target ? 'REMOTE_IMAGE' : 'LOCAL_IMAGE',
          kind: 'DOCKER_IMAGE',
          storageKey: p.reference,
          imageReference: p.reference,
          imageId: built.Id,
          builtImagePlatform: inspectedPlatform(built),
          serverId: p.serverId,
          name: p.name,
          artifactDefinitionId: p.definitionId,
          physical,
          rebuildRecipe: p.recipe,
          rebuildParent: { artifactId: p.artifactId, imageId: p.oldImageId, serverId: p.serverId },
          composeYaml: parent?.row.compose_yaml ?? undefined,
        },
        undefined,
        async (tx) => {
          signal.throwIfAborted();
          if (!ctx.leaseOwner || !(await lockTaskLease(tx, task.id, ctx.leaseOwner)))
            throw new TaskLeaseUnavailableError();
        },
      );
      ctx.log('已登记新镜像 ' + built.Id + '，产物 ' + result.id + '\n', target?.id);
      if (targetRun) await ctx.finishTarget(targetRun, 'SUCCESS', 0);
    } catch (error) {
      if (targetRun)
        await ctx.finishTarget(
          targetRun,
          ctx.signal.aborted ? 'CANCELLED' : 'FAILED',
          null,
          error instanceof Error ? error.message : '镜像重建失败',
        );
      throw error;
    }
  }
}
