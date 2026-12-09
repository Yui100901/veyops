import { DockerResources } from '../../infrastructure/docker/resources';
import { enginePlatform } from '../../infrastructure/docker/images';
import {
  ConflictException,
  GoneException,
  Injectable,
  Logger,
  type OnApplicationBootstrap,
  ServiceUnavailableException,
} from '@nestjs/common';
import type { Readable } from 'node:stream';
import type { Kysely } from 'kysely';
import { DatabaseService } from '../../core/database/database.service';
import type { Database } from '../../core/database/schema';
import { SshService, type SshTarget } from '../../infrastructure/ssh/ssh.service';
import { AuditService } from '../audit/audit.service';
import { TargetResolver } from '../command-center/target-resolver.service';
import { SystemSettingsService } from '../system/system-settings.service';
import { lockServerQueue } from '../tasks/server-execution-queue';
import { TasksService } from '../tasks/tasks.service';
import { ImageInventoryService } from './image-inventory.service';
import { importPlatformIssue } from './image-operation-commands';
import { imageTaskName, type ImageOperationSnapshot } from './image-operation.types';
import {
  cleanupImageImportPreviews,
  getStagedImageImport,
  releaseStagedImageImport,
  removeImageImport,
  retainImageImport,
  stageImageImport,
  type ImageImportPreview,
} from './offline-image-archive';

@Injectable()
export class ImageImportService implements OnApplicationBootstrap {
  private readonly logger = new Logger(ImageImportService.name);
  constructor(
    private readonly database: DatabaseService,
    private readonly targets: TargetResolver,
    private readonly ssh: SshService,
    private readonly inventory: ImageInventoryService,
    private readonly tasks: TasksService,
    private readonly settings: SystemSettingsService,
    private readonly audit: AuditService,
  ) {}

  async onApplicationBootstrap() {
    await cleanupImageImportPreviews().catch(() => {
      this.logger.warn('离线镜像预览暂未完成清理，将在下次上传时重试。');
    });
  }

  async assess(target: SshTarget, images: ImageImportPreview['images'], signal?: AbortSignal) {
    const [targetPlatform, engineId] = await this.ssh
      .withDocker(target, { timeout: 25, signal }, (engine) =>
        Promise.all([enginePlatform(engine), new DockerResources(engine).identity()]),
      )
      .catch(() => {
        throw new ServiceUnavailableException(
          '无法读取目标服务器的 Docker 平台，请检查连接与 Docker 服务。',
        );
      });
    const issues = images
      .map((image) => importPlatformIssue(image, targetPlatform))
      .filter((message): message is string => Boolean(message));
    issues.push(...(await this.inventory.importTagConflicts(target.id, images)));
    return { engineId, targetPlatform, issues, canImport: issues.length === 0 };
  }

  async preview(input: Readable, serverId: string, userId: string) {
    const { targetHash } = await this.targets.preview({ serverIds: [serverId] });
    const staged = await stageImageImport(
      input,
      { userId, serverId, targetHash },
      async (images) => {
        const [target] = await this.targets.resolveForExecution({
          serverIds: [serverId],
          expectedTargetHash: targetHash,
        });
        return this.assess(target!, images);
      },
    );
    const { uploadId, checksum, sizeBytes, images, expiresAt, assessment } = staged;
    return { uploadId, checksum, sizeBytes, images, expiresAt, ...assessment };
  }

  private releasePreview(uploadId: string, userId: string, serverId: string) {
    return releaseStagedImageImport(uploadId, userId, serverId).catch(() => {
      this.logger.warn(`镜像预览 ${uploadId} 暂存文件将在过期后重试清理。`);
    });
  }

  private async existing(db: Kysely<Database>, key: string) {
    const row = await db
      .selectFrom('tasks')
      .select(['id', 'name', 'deleted_at'])
      .where('idempotency_key', '=', key)
      .executeTakeFirst();
    if (row?.deleted_at != null) throw new GoneException('此次导入任务已删除，请重新上传归档。');
    if (row) return { tasks: [{ id: row.id, name: row.name }] };
  }

  async confirm(uploadId: string, serverId: string, userId: string) {
    const key = `image-import:${userId}:${serverId}:${uploadId}`;
    const existing = await this.existing(this.database.db, key);
    if (existing) return existing;
    try {
      return await this.create(uploadId, serverId, userId, key);
    } catch (error) {
      // A concurrent confirmation may already have committed and released its preview.
      const previous = await this.existing(this.database.db, key);
      if (previous) return previous;
      throw error;
    }
  }

  private async create(uploadId: string, serverId: string, userId: string, key: string) {
    const staged = await getStagedImageImport(uploadId, userId, serverId);
    const selection = { serverIds: [serverId], expectedTargetHash: staged.targetHash };
    const [target] = await this.targets.resolveForExecution(selection);
    const assessment = await this.assess(target!, staged.images);
    if (!staged.engineId || staged.engineId !== assessment.engineId)
      throw new ConflictException('预览时的 Docker 引擎已变化，请重新上传归档');
    if (!assessment.canImport) throw new ConflictException(assessment.issues.join('\n'));
    const settings = await this.settings.get();
    const { checksum, sizeBytes, images } = staged;
    const first = images[0]!;
    const image: ImageOperationSnapshot = {
      operation: 'IMPORT',
      engineIds: { [serverId]: staged.engineId },
      reference: first.tags[0] ?? first.imageId,
      imageId: first.imageId,
      archive: { checksum, sizeBytes, images },
    };
    const name = imageTaskName(image);
    let file: { taskId: string; logKey: string | null } | undefined;
    try {
      const result = await this.database.db.transaction().execute(async (tx) => {
        await lockServerQueue(tx, serverId);
        const previous = await this.existing(tx, key);
        if (previous) return previous;
        const targets = await this.targets.resolveForExecution(selection, tx);
        const id = await this.tasks.createInTransaction(
          tx,
          {
            type: 'IMAGE_OPERATION',
            name,
            idempotencyKey: key,
            payload: {
              imageOperation: image,
              targets,
              steps: [{ name: '导入镜像', command: '' }],
              strategy: 'SEQUENTIAL',
              failurePolicy: 'STOP',
              maxParallel: 1,
              timeout: settings.defaultOperationTimeoutSeconds,
            },
          },
          userId,
        );
        const task = await tx
          .selectFrom('tasks')
          .select('log_file_key')
          .where('id', '=', id)
          .executeTakeFirstOrThrow();
        file = { taskId: id, logKey: task.log_file_key };
        await retainImageImport(uploadId, userId, serverId, id, task.log_file_key);
        await this.audit.record(
          userId,
          'image.import',
          'task',
          id,
          {
            targetServerId: serverId,
            checksum,
            sizeBytes,
            imageIds: images.map((item) => item.imageId),
          },
          tx,
        );
        return { tasks: [{ id, name }] };
      });
      await this.releasePreview(uploadId, userId, serverId);
      return result;
    } catch (error) {
      if (file) {
        // A failed commit acknowledgement may still have persisted the task.
        const { taskId, logKey } = file;
        try {
          const task = await this.database.db
            .selectFrom('tasks')
            .select('id')
            .where('id', '=', taskId)
            .executeTakeFirst();
          if (!task) await removeImageImport(taskId, logKey);
        } catch {
          this.logger.warn(`无法清理未提交的镜像导入文件 ${taskId}`);
        }
      }
      throw error;
    }
  }
}
