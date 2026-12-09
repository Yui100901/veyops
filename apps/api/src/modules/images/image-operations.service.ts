import type { DockerEngine } from '../../infrastructure/docker/engine';
import { dockerEndpointKey } from '../../infrastructure/docker/endpoint';
import { ImageTargetReview } from './image-target-review';
import { DockerResources } from '../../infrastructure/docker/resources';
import { createContainer, createSpec } from './container-create';
import { withImageLock } from './locked-engine';
import {
  inspectImage,
  imageUsers,
  removeImage,
  enginePlatform,
  supportsPlatform,
  inspectedPlatform,
  tagImage,
  pushImage,
  verifyPushedTag,
} from '../../infrastructure/docker/images';
import {
  BadRequestException,
  ConflictException,
  ForbiddenException,
  Injectable,
  NotFoundException,
  OnModuleInit,
} from '@nestjs/common';
import { plainToInstance } from 'class-transformer';
import { validate } from 'class-validator';
import { DatabaseService } from '../../core/database/database.service';
import { MultiTargetExecutor } from '../../infrastructure/ssh/multi-target.executor';
import {
  SshExecutionError,
  SshService,
  type SshTarget,
} from '../../infrastructure/ssh/ssh.service';
import { ArtifactPhysicalService } from '../artifacts/artifact-physical.service';
import { AuditService } from '../audit/audit.service';
import type { CurrentUser } from '../auth/auth.decorators';
import { TargetResolver } from '../command-center/target-resolver.service';
import { shellQuote } from '../pipelines/pipeline.validation';
import { RegistriesService } from '../registries/registries.service';
import { SystemSettingsService } from '../system/system-settings.service';
import { TaskHandlerRegistry } from '../tasks/task-handler.registry';
import { TasksService } from '../tasks/tasks.service';
import { lockServerQueue } from '../tasks/server-execution-queue';
import type { TaskExecutionContext, TaskRecord } from '../tasks/tasks.types';
import { ImageInventoryService } from './image-inventory.service';
import { ImageImportService } from './image-import.service';
import { imageImportTaskPath } from './offline-image-archive';
import {
  imageReference,
  dockerRegistryHost,
  ImageOperationDto,
  operationSelections,
} from './image-operation.dto';
import {
  imageOperationSummary,
  imageOperationLabels,
  imageTaskName,
  type ImageOperationSnapshot,
} from './image-operation.types';
import { readImageExport, saveImageExport } from './image-export-file';
import { imageArchiveName, writeArchiveCommand } from './image-operation-commands';

@Injectable()
export class ImageOperationsService implements OnModuleInit {
  constructor(
    private readonly database: DatabaseService,
    private readonly tasks: TasksService,
    private readonly handlers: TaskHandlerRegistry,
    private readonly executor: MultiTargetExecutor,
    private readonly ssh: SshService,
    private readonly targets: TargetResolver,
    private readonly settings: SystemSettingsService,
    private readonly physical: ArtifactPhysicalService,
    private readonly registries: RegistriesService,
    private readonly inventory: ImageInventoryService,
    private readonly audit: AuditService,
    private readonly imports: ImageImportService,
    private readonly review: ImageTargetReview,
  ) {}

  onModuleInit() {
    this.handlers.register({
      type: 'IMAGE_OPERATION',
      execute: (task, context) => this.run(task, context),
    });
  }

  async previewDeletion(dto: ImageOperationDto) {
    if (dto.operation !== 'DELETE') throw new BadRequestException('请选择删除镜像');
    const selected = operationSelections(dto);
    const targets = await this.targets.resolve({
      serverIds: [...new Set(selected.map((i) => i.serverId!))],
    });
    const { items, canDelete, review } = await this.review.capture(dto, selected, targets);
    return { items, canDelete, review };
  }

  async create(input: ImageOperationDto, userId: string) {
    // Agent proposals use the same validation and atomic batch insertion as the HTTP entry point.
    const dto = plainToInstance(ImageOperationDto, input);
    if ((await validate(dto, { whitelist: true, forbidNonWhitelisted: true })).length)
      throw new BadRequestException('镜像操作字段、来源或目标格式无效');
    const selected = operationSelections(dto);
    const settings = await this.settings.get();
    const registry = dto.registryId ? await this.registries.get(dto.registryId) : undefined;
    if (
      registry &&
      selected.some(
        ({ reference }) =>
          imageReference(reference).host !== dockerRegistryHost(registry.registryUrl),
      )
    )
      throw new BadRequestException('镜像引用与所选 Registry 地址不匹配');
    const ids = [
      ...new Set([
        ...selected.flatMap((i) => (i.serverId ? [i.serverId] : [])),
        ...(dto.targetServerIds ?? []),
      ]),
    ];
    const endpoints = await this.targets.resolve({ serverIds: ids });
    const checked = await this.review.capture(dto, selected, endpoints);
    if (dto.operation === 'DELETE') {
      if (dto.deleteReview && dto.deleteReview !== checked.review)
        throw new ConflictException('删除范围已变化，请重新预览');
      const blocked = checked.items.find((i) => i.reasons.length);
      if (blocked)
        throw new ConflictException(blocked.reference + '：' + blocked.reasons.join('、'));
    }
    return this.database.db.transaction().execute(async (tx) => {
      const targets = new Map(
        (await this.targets.resolve({ serverIds: ids }, tx)).map((t) => [t.id, t]),
      );
      for (const original of endpoints) this.assertEndpoint(original, targets.get(original.id));
      // Order all locks in the batch, including sources shared by multiple transfers.
      for (const id of [...targets.keys()].sort()) await lockServerQueue(tx, id);
      const tasks = [];
      for (const item of selected) {
        const source = item.serverId ? targets.get(item.serverId) : undefined;
        const image: ImageOperationSnapshot = {
          operation: dto.operation,
          reference: item.reference,
          imageId: item.imageId,
          ...(dto.newReference && { newReference: dto.newReference }),
          ...(dto.container && {
            container: createSpec(dto.container, item.serverId!, item.imageId!),
          }),
          source,
          destination: dto.destination,
          directory: dto.directory,
          ...(registry && {
            registry: {
              id: registry.id,
              registryUrl: registry.registryUrl,
              credentialId: registry.credentialId,
            },
          }),
        };
        const destinations = dto.targetServerIds?.map((id) => targets.get(id)!) ?? [source!];
        const participants =
          source && destinations.some((t) => t.id !== source.id)
            ? [source, ...destinations.filter((t) => t.id !== source.id)]
            : destinations;
        image.engineIds = Object.fromEntries(
          participants
            .filter((t) => checked.engineIds[t.id])
            .map((t) => [t.id, checked.engineIds[t.id]!]),
        );
        if (dto.operation === 'DELETE')
          image.deletionIdentity = checked.items.find(
            (i) => i.serverId === item.serverId && i.imageId === item.imageId,
          )!.identity;
        if (participants !== destinations)
          image.destinationServerIds = destinations.map((t) => t.id);
        const label = imageOperationLabels[image.operation];
        const name = imageTaskName(image);
        const id = await this.tasks.createInTransaction(
          tx,
          {
            type: 'IMAGE_OPERATION',
            name,
            payload: {
              imageOperation: image,
              targets: participants,
              steps: [{ name: label, command: '' }],
              strategy: 'PARALLEL',
              failurePolicy: 'CONTINUE',
              maxParallel: settings.defaultMaxParallelTargets,
              timeout: settings.defaultOperationTimeoutSeconds,
            },
          },
          userId,
        );
        await this.audit.record(
          userId,
          'image.' + image.operation.toLowerCase(),
          'task',
          id,
          {
            reference: item.reference,
            sourceServerId: item.serverId,
            ...(dto.newReference && { newReference: dto.newReference }),
            ...(registry && { registryId: registry.id }),
            targetServerIds: destinations.map((t) => t.id),
          },
          tx,
        );
        tasks.push({
          id,
          name,
          reference: item.reference,
          serverId: item.serverId,
          downloadUrl: imageOperationSummary(id, image).downloadUrl,
        });
      }
      return { tasks };
    });
  }

  private async run(task: TaskRecord, context: TaskExecutionContext) {
    const image = task.payload.imageOperation!;
    const perform = async (target: SshTarget, parent: AbortSignal) => {
      const deadline = AbortSignal.timeout(task.payload.timeout * 1000);
      const signal = AbortSignal.any([parent, deadline]);
      const log = (text: string) => context.log(text, target.id);
      try {
        await this.recheckTargets(target, image.source);
        await this.operate(task.id, image, target, signal, log);
      } catch (error) {
        if (parent.aborted)
          throw new SshExecutionError('操作已取消，请核对 Docker 实际状态', 'CANCELLED');
        if (deadline.aborted)
          throw new SshExecutionError('镜像操作超时，请核对 Docker 实际状态', 'TIMED_OUT');
        throw error;
      }
      if (image.operation !== 'EXPORT') {
        try {
          if ((await this.inventory.refresh(target.id)).stale)
            log('镜像操作已完成，服务器当前无法刷新镜像清单。\n');
        } catch {
          log('镜像操作已完成，清单刷新失败，请重新采集。\n');
        }
      }
      return { exitCode: 0 };
    };
    if (!image.destinationServerIds) return this.executor.execute(task, context, perform);

    // Reserve source and destinations in a single transaction. Holding a source while
    // waiting for another task's destination would deadlock opposite-direction transfers.
    const sourceId = image.source!.id;
    const entries = await context.startTargetsTogether!(task.payload.targets.map((t) => t.id));
    const sourceEntry = entries.get(sourceId)!;
    const remaining = new Set(entries.values());
    type Outcome = Parameters<TaskExecutionContext['finishTarget']>;
    let sourceResult: Outcome | undefined,
      firstFailure: Outcome | undefined,
      succeeded = false;
    const destinations = task.payload.targets.filter((t) =>
      image.destinationServerIds!.includes(t.id),
    );
    try {
      await this.executor.execute(
        { ...task, payload: { ...task.payload, targets: destinations } },
        {
          ...context,
          tryStartTarget: async (id) => entries.get(id),
          finishTarget: async (...outcome: Outcome) => {
            if (outcome[1] === 'SUCCESS') succeeded = true;
            else firstFailure ??= outcome;
            if (outcome[0] === sourceEntry) sourceResult = outcome;
            else {
              await context.finishTarget(...outcome);
              remaining.delete(outcome[0]);
            }
          },
        },
        perform,
      );
    } finally {
      for (const targetEntry of remaining) {
        if (targetEntry === sourceEntry && sourceResult)
          await context.finishTarget(...sourceResult);
        else if (targetEntry === sourceEntry && succeeded)
          await context.finishTarget(sourceEntry, 'SUCCESS', 0);
        else if (targetEntry === sourceEntry && firstFailure)
          await context.finishTarget(
            sourceEntry,
            firstFailure[1],
            firstFailure[2],
            firstFailure[3],
          );
        else
          await context.finishTarget(
            targetEntry,
            context.signal.aborted ? 'CANCELLED' : 'NEEDS_ATTENTION',
            null,
            '镜像操作已中断',
          );
      }
    }
  }

  private async recheckTargets(target: SshTarget, source?: SshTarget) {
    const snapshots = source && source.id !== target.id ? [target, source] : [target];
    const current = await this.targets.resolve({ serverIds: snapshots.map((t) => t.id) });
    for (const old of snapshots)
      this.assertEndpoint(
        old,
        current.find((t) => t.id === old.id),
      );
  }

  private assertEndpoint(old: SshTarget, fresh?: SshTarget) {
    if (!fresh || dockerEndpointKey(old) !== dockerEndpointKey(fresh))
      throw new ConflictException('服务器 SSH 配置或 Docker 套接字已变化，请重新提交');
  }

  private async command(
    target: SshTarget,
    script: string,
    signal: AbortSignal,
    log: (text: string) => void,
  ) {
    let diagnostic = '';
    const result = await this.ssh.execute(
      target,
      'bash -c ' + shellQuote('set -euo pipefail\n' + script),
      {
        timeout: 3600,
        signal,
        onData: (text, stream) => {
          log(text);
          if (stream === 'stderr') diagnostic = (diagnostic + text).slice(-320);
        },
      },
    );
    if (result.exitCode !== 0)
      throw new ConflictException(
        diagnostic.trim() || 'Docker 命令失败（退出码 ' + result.exitCode + '）',
      );
  }

  private async operate(
    taskId: string,
    image: ImageOperationSnapshot,
    target: SshTarget,
    signal: AbortSignal,
    log: (text: string) => void,
  ) {
    const { operation, reference, source, imageId, destination, registry } = image;
    const expected = (id: string) => {
      const identity = image.engineIds?.[id];
      if (!identity) throw new ConflictException('任务缺少 Docker 引擎身份，请重新提交');
      return identity;
    };
    const withTarget = (work: (engine: DockerEngine) => Promise<void>) =>
      withImageLock(
        this.ssh,
        target,
        signal,
        async (engine) => {
          if ((await new DockerResources(engine).identity()) !== expected(target.id))
            throw new ConflictException('Docker 引擎已变化，请重新提交');
          await work(engine);
        },
        true,
      );
    if (operation === 'IMPORT') {
      const archive = image.archive!;
      const { log_file_key: key } = await this.database.db
        .selectFrom('tasks')
        .select('log_file_key')
        .where('id', '=', taskId)
        .executeTakeFirstOrThrow();
      const local = await imageImportTaskPath(taskId, key);
      return this.physical.withImageStage(target, signal, async (stage) => {
        const remote = stage + '/import.tar';
        await this.ssh.upload(target, local, remote, { timeout: 3600, signal });
        const checked = await this.imports.assess(target, archive.images, signal);
        if (!checked.canImport) throw new ConflictException(checked.issues.join('\n'));
        await withTarget(async (engine) => {
          if ((await enginePlatform(engine)) !== checked.targetPlatform)
            throw new ConflictException('目标平台已变化');
          const verify = async () => {
            let complete = true;
            for (const image of archive.images) {
              for (const ref of [image.imageId, ...image.tags]) {
                const current = await inspectImage(engine, ref);
                if (!current) {
                  complete = false;
                  continue;
                }
                if (
                  current.Id !== image.imageId ||
                  current.Os !== image.os ||
                  current.Architecture !== image.architecture ||
                  (image.variant && !supportsPlatform(inspectedPlatform(current), image.platform))
                )
                  throw new ConflictException('目标镜像身份或平台冲突');
              }
            }
            return complete;
          };
          if (!(await verify())) {
            await this.physical.loadVerifiedArchive(target, remote, archive, engine, signal);
            if (!(await verify())) throw new ConflictException('导入后未找到预期镜像或标签');
          }
        });
      });
    }
    if (operation === 'CREATE_CONTAINER')
      return withTarget((engine) =>
        createContainer(engine, image.container!, target.id, imageId!, reference, taskId, log),
      );
    if (operation === 'TAG' || operation === 'PUSH' || operation === 'UNTAG') {
      return withTarget(async (engine) => {
        const src = await inspectImage(engine, reference);
        if (!src || src.Id !== imageId)
          throw new ConflictException('所选镜像或标签已变化，请刷新清单');
        if (operation === 'UNTAG') {
          const canonical = imageReference(reference).canonical;
          const tags = (src.RepoTags ?? [])
            .filter((t) => t !== '<none>:<none>')
            .map((t) => imageReference(t).canonical);
          if (!tags.includes(canonical) || !tags.some((t) => t !== canonical))
            throw new ConflictException('这是镜像最后一个本地标签。请使用删除镜像核对影响');
          await this.inventory.assertTagWritable(target.id, reference);
          await removeImage(engine, reference);
          if (
            (await inspectImage(engine, reference)) ||
            (await inspectImage(engine, src.Id))?.Id !== src.Id
          )
            throw new ConflictException('移除标签后镜像状态已变化，请刷新清单');
          log('已移除本地标签 ' + reference + '，保留镜像 ' + src.Id + '\n');
          return;
        }
        if (operation === 'TAG') {
          const name = image.newReference!;
          const prior = await inspectImage(engine, name);
          if (prior && prior.Id !== imageId)
            throw new ConflictException('目的标签已经指向其他镜像');
          if (!prior) {
            await this.inventory.assertTagWritable(target.id, name);
            await tagImage(engine, src.Id, name);
          }
          if ((await inspectImage(engine, name))?.Id !== src.Id)
            throw new ConflictException('新标签身份核验失败');
          log('已核对本地标签 ' + name + ' → ' + src.Id + '\n');
          return;
        }
        const parsed = imageReference(reference);
        const current = registry && (await this.registries.get(registry.id));
        if (
          !current ||
          !registry ||
          current.registryUrl !== registry.registryUrl ||
          current.credentialId !== registry.credentialId ||
          dockerRegistryHost(current.registryUrl) !== parsed.host
        )
          throw new ConflictException('Registry 配置已变化，请重新确认');
        const repository = parsed.canonical.slice(0, parsed.canonical.lastIndexOf(':'));
        const auth = await this.physical.registryAuth(current);
        const digest = await pushImage(engine, repository, parsed.tag!, auth);
        await verifyPushedTag(engine, parsed.canonical, digest, auth);
        if ((await inspectImage(engine, reference))?.Id !== src.Id)
          throw new ConflictException('推送期间本地标签已变化，请核对仓库摘要 ' + digest);
        log('已推送 ' + repository + '@' + digest + '\n');
      });
    }
    if (operation === 'DELETE') {
      return withTarget(async (engine) => {
        const [now] = await this.review.deletions(engine, target, [
          { reference, imageId: imageId!, serverId: target.id },
        ]);
        if (!now || now.reasons.length || now.identity !== image.deletionIdentity)
          throw new ConflictException(
            now?.reasons.join('、') || '镜像身份或引用已变化，请重新预览',
          );
        if ((await new DockerResources(engine).identity()) !== expected(target.id))
          throw new ConflictException('删除前 Docker 引擎已变化');
        await removeImage(engine, imageId!);
      });
    }
    if (operation === 'PULL') {
      const parsed = imageReference(reference);
      const checked = registry ? await this.registries.get(registry.id) : undefined;
      if (
        registry &&
        (!checked ||
          checked.registryUrl !== registry.registryUrl ||
          checked.credentialId !== registry.credentialId ||
          dockerRegistryHost(checked.registryUrl) !== parsed.host)
      )
        throw new ConflictException('Registry 配置已变化，请重新提交拉取');
      const auth = await this.physical.registryAuth(checked);
      return withTarget(async (engine) => {
        if (!parsed.digest) {
          await this.inventory.assertTagWritable(target.id, reference);
          const old = await inspectImage(engine, reference);
          if (old && (await imageUsers(engine, old.Id)).length)
            throw new ConflictException('目标标签对应镜像有容器使用，请按 Digest 拉取独立版本');
        }
        await new DockerResources(engine).pull(parsed.canonical, auth);
        if (!(await inspectImage(engine, parsed.canonical))) throw Error('拉取后无法验证镜像');
      });
    }
    const id = imageId!;
    const tagged =
      operation === 'MIGRATE' && reference !== id && !imageReference(reference).digest
        ? reference
        : undefined;
    if (tagged) await this.inventory.assertTagWritable(target.id, tagged);
    return this.physical.withDockerImageArchive(
      source!,
      reference,
      id,
      signal,
      async (archive, receipt, platform) => {
        if (destination === 'DOWNLOAD') {
          const row = await this.database.db
            .selectFrom('tasks')
            .select('log_file_key')
            .where('id', '=', taskId)
            .executeTakeFirstOrThrow();
          await saveImageExport(taskId, row.log_file_key, async (path) => {
            await this.physical.downloadVerifiedArchive(source!, archive, path, receipt, signal);
            signal.throwIfAborted();
          });
          log('镜像归档已校验，可在任务详情下载。\n');
          return;
        }
        const finish = async (path: string) => {
          if (operation !== 'MIGRATE')
            return this.command(
              target,
              writeArchiveCommand(
                image.directory!,
                imageArchiveName(id, reference),
                path,
                receipt.checksum,
              ),
              signal,
              log,
            );
          return withTarget(async (engine) => {
            if (!supportsPlatform(await enginePlatform(engine), platform))
              throw new ConflictException('源与目标平台不一致');
            if (tagged) {
              const prior = await inspectImage(engine, tagged);
              if (prior && prior.Id !== id) throw new ConflictException('目标标签已用于其他镜像');
            }
            if (!(await inspectImage(engine, id))) {
              await this.physical.loadVerifiedArchive(target, path, receipt, engine, signal, true);
              if ((await inspectImage(engine, id))?.Id !== id)
                throw Error('镜像导入后身份核验失败');
            }
            if (tagged) {
              await tagImage(engine, id, tagged);
              if ((await inspectImage(engine, tagged))?.Id !== id) throw Error('镜像标签核验失败');
            }
          });
        };
        if (source!.id === target.id) return finish(archive);
        await this.physical.withImageStage(target, signal, async (stage) => {
          const path = stage + '/image.tar.gz';
          const { mode } = await this.physical.transferServerArchive(
            source!,
            archive,
            target,
            path,
            receipt,
            signal,
          );
          log((mode === 'DIRECT' ? '服务器直传' : '管理端中转') + '已完成。\n');
          await finish(path);
        });
      },
      expected(source!.id),
    );
  }

  async download(taskId: string, serverId: string, user: CurrentUser) {
    const row = await this.database.db
      .selectFrom('tasks')
      .select(['payload_json', 'created_by', 'log_file_key', 'status'])
      .where('id', '=', taskId)
      .where('deleted_at', 'is', null)
      .where('task_type', '=', 'IMAGE_OPERATION')
      .executeTakeFirst();
    const image = row && (JSON.parse(row.payload_json) as TaskRecord['payload']).imageOperation;
    if (
      !row ||
      !image?.imageId ||
      image.destination !== 'DOWNLOAD' ||
      row.status !== 'SUCCESS' ||
      image.source?.id !== serverId
    )
      throw new NotFoundException('该任务没有可下载的镜像归档');
    if (user.role !== 'ADMIN' && user.id !== row.created_by)
      throw new ForbiddenException('只能下载自己任务的镜像归档');
    return readImageExport(
      taskId,
      row.log_file_key,
      imageArchiveName(image.imageId, image.reference),
    );
  }
}
