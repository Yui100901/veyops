import {
  BadRequestException,
  ConflictException,
  Injectable,
  Logger,
  NotFoundException,
  OnModuleInit,
} from '@nestjs/common';
import { randomUUID } from 'node:crypto';
import { lockProjectGraph } from '../projects/project-guards';
import type { Transaction } from 'kysely';
import { DatabaseService } from '../../core/database/database.service';
import type { Database } from '../../core/database/schema';
import type { SshTarget } from '../../infrastructure/ssh/ssh.service';
import { AuditService } from '../audit/audit.service';
import { TasksService } from '../tasks/tasks.service';
import { TaskHandlerRegistry } from '../tasks/task-handler.registry';
import { lockTaskLease, TaskLeaseUnavailableError } from '../tasks/task-lease';
import type { TaskExecutionContext, TaskRecord } from '../tasks/tasks.types';
import {
  PostgresProtectionEngine,
  ProtectionEngineError,
  type PhysicalCopy,
  type ProtectionStage,
} from './postgres-protection-engine';
import {
  assertScope,
  lockScope,
  lockServiceRow,
  latestSuccessfulCopy,
  makeConfig,
  configView,
  copyView,
  copyRow,
  cleanupBatchSize,
  hostIdentity,
  identityMatches,
  jobsQuery,
  jobsView,
  nextSchedule,
  originalVault,
  pgIdentity,
  removable,
  runningStatuses,
  day,
  type Scope,
  type Config,
  type Copy,
  type JobSnapshot,
  type Kind,
  type Trigger,
} from './service-protection-data';
import type { ProtectionInput } from './service-protection.dto';

function registeredArchive(row: Copy, vaultServer: string): PhysicalCopy | null {
  try {
    const copy: PhysicalCopy | null = JSON.parse(row.physical_json);
    return copy?.id === row.id && vaultServer === row.storage_server_id ? copy : null;
  } catch {
    return null;
  }
}

type Tx = Transaction<Database>;
const names: Record<Kind, string> = {
  BACKUP: '备份服务 PostgreSQL',
  VERIFY: '验证 PostgreSQL 副本恢复',
  CLEANUP: '清理到期 PostgreSQL 副本',
};
const safeErrors = new Set([
  'BACKUP_FAILED',
  'STORAGE_FAILED',
  'TOOL_VERSION_MISMATCH',
  'INTEGRITY_FAILED',
  'ISOLATION_FAILED',
  'RESTORE_FAILED',
  'CHECK_FAILED',
  'CLEANUP_FAILED',
  'AUTHORIZATION_CHANGED',
]);

@Injectable()
export class ServiceProtectionService implements OnModuleInit {
  private readonly logger = new Logger(ServiceProtectionService.name);

  constructor(
    private readonly database: DatabaseService,
    private readonly tasks: TasksService,
    private readonly registry: TaskHandlerRegistry,
    private readonly engine: PostgresProtectionEngine,
    private readonly audit: AuditService,
  ) {}
  onModuleInit() {
    this.registry.register({
      type: 'SERVICE_PROTECTION',
      execute: (task, context) => this.execute(task, context),
      onFinalize: async (tx, task, _userId, status) => {
        const action = task.payload.serviceProtection;
        if (action?.action === 'VERIFY' && action.copyId && status === 'SUCCESS') {
          const job = await tx
            .selectFrom('service_protection_jobs')
            .select(['service_id', 'verified_at'])
            .where('task_id', '=', task.id)
            .executeTakeFirstOrThrow();
          if (job.verified_at !== null) {
            const row = await tx
              .selectFrom('tasks')
              .select('project_id')
              .where('id', '=', task.id)
              .executeTakeFirstOrThrow();
            await lockServiceRow(tx, { serviceId: job.service_id, projectId: row.project_id! });
            await tx
              .updateTable('service_protection_copies')
              .set({ last_verified_at: job.verified_at })
              .where('id', '=', action.copyId)
              .execute();
          }
        }
        return undefined;
      },
    });
  }

  async detail(scope: Scope, editable: boolean) {
    const db = this.database.db;
    await assertScope(db, scope);
    const copies = db
      .selectFrom('service_protection_copies')
      .selectAll()
      .where('service_id', '=', scope.serviceId)
      .orderBy('created_at', 'desc')
      .orderBy('id', 'desc');
    const jobs = jobsView(db, scope.serviceId)
      .orderBy('j.created_at', 'desc')
      .orderBy('j.task_id', 'desc');
    const [config, latest, verified, recent, history] = await Promise.all([
      db
        .selectFrom('service_protection_configs')
        .selectAll()
        .where('service_id', '=', scope.serviceId)
        .executeTakeFirst(),
      latestSuccessfulCopy(db, scope.serviceId).selectAll('c').executeTakeFirst(),
      jobsView(db, scope.serviceId)
        .where('j.kind', '=', 'VERIFY')
        .where('j.verified_at', 'is not', null)
        .where('t.status', '=', 'SUCCESS')
        .orderBy('j.verified_at', 'desc')
        .orderBy('j.task_id', 'desc')
        .limit(1)
        .executeTakeFirst(),
      copies.limit(50).execute(),
      jobs.limit(50).execute(),
    ]);
    return {
      config: config ? configView(config, editable) : null,
      latestBackup: latest ? copyView(latest) : null,
      latestVerification: verified ?? null,
      copies: recent.map(copyView),
      jobs: history,
    };
  }
  async list(scope: Scope, kind: 'copies' | 'jobs', page: number) {
    const db = this.database.db,
      pageSize = 25;
    await assertScope(db, scope);
    const copies = db
      .selectFrom('service_protection_copies')
      .where('service_id', '=', scope.serviceId);
    const count =
      kind === 'copies'
        ? await copies.select((e) => e.fn.countAll<number>().as('n')).executeTakeFirstOrThrow()
        : await jobsQuery(db, scope.serviceId)
            .select((e) => e.fn.countAll<number>().as('n'))
            .executeTakeFirstOrThrow();
    const total = Number(count.n);
    page = Math.min(page, Math.max(1, Math.ceil(total / pageSize)));
    const offset = (page - 1) * pageSize;
    const items =
      kind === 'copies'
        ? (
            await copies
              .selectAll()
              .orderBy('created_at', 'desc')
              .orderBy('id', 'desc')
              .limit(pageSize)
              .offset(offset)
              .execute()
          ).map(copyView)
        : await jobsView(db, scope.serviceId)
            .orderBy('j.created_at', 'desc')
            .orderBy('j.task_id', 'desc')
            .limit(pageSize)
            .offset(offset)
            .execute();
    return { items, total, page, pageSize };
  }
  async save(scope: Scope, input: ProtectionInput, userId: string) {
    return this.database.db.transaction().execute(async (tx) => {
      await lockProjectGraph(tx);
      await lockScope(tx, scope);
      const before = await tx
        .selectFrom('service_protection_configs')
        .selectAll()
        .where('service_id', '=', scope.serviceId)
        .executeTakeFirst();
      if (input.expectedRevision !== (before?.revision ?? 0))
        throw new ConflictException('配置已更新，请刷新后重试');
      const active = await jobsQuery(tx, scope.serviceId)
        .select('j.task_id')
        .where('t.status', 'in', runningStatuses)
        .executeTakeFirst();
      if (active) throw new ConflictException('数据保护任务结束后再修改配置');
      const c = await makeConfig(tx, input),
        now = Date.now();
      const values = {
        service_id: scope.serviceId,
        project_id: scope.projectId,
        config_json: JSON.stringify(c),
        owner_id: userId,
        next_at: nextSchedule(c.cron, c.timeZone, now),
        revision: (before?.revision ?? 0) + 1,
        cleanup_at: now,
        updated_at: now,
      };
      const row = await tx
        .insertInto('service_protection_configs')
        .values(values)
        .onConflict((o) => o.column('service_id').doUpdateSet(values))
        .returningAll()
        .executeTakeFirstOrThrow();
      await this.audit.record(
        userId,
        'service-protection.configure',
        'service',
        scope.serviceId,
        {
          revision: row.revision,
          sourceServerId: c.source.target.id,
          storageServerId: c.storage.target.id,
          validationServerId: c.validation?.target.id ?? null,
        },
        tx,
      );
      return configView(row, true);
    });
  }
  async pin(scope: Scope, id: string, pinned: boolean, userId: string) {
    return this.database.db.transaction().execute(async (tx) => {
      await lockScope(tx, scope);
      const copy = await copyRow(tx, scope.serviceId, id);
      if (copy.status !== 'AVAILABLE') throw new ConflictException('只能固定可用副本');
      await tx
        .updateTable('service_protection_copies')
        .set({ pinned: Number(pinned) })
        .where('id', '=', id)
        .execute();
      await this.audit.record(
        userId,
        'service-protection.pin',
        'service',
        scope.serviceId,
        { copyId: id, pinned },
        tx,
      );
      return { pinned };
    });
  }
  async submit(scope: Scope, kind: Kind, copyId: string | null, userId: string) {
    const id = await this.database.db.transaction().execute(async (tx) => {
      await lockScope(tx, scope);
      return this.enqueue(tx, scope, kind, copyId, userId, 'MANUAL');
    });
    if (!id) throw new ConflictException('任务未创建，请刷新后重试');
    return { taskId: id };
  }

  private async enqueue(
    tx: Tx,
    scope: Scope,
    kind: Kind,
    selected: string | null,
    userId: string,
    trigger: Trigger,
  ): Promise<string | null> {
    const row = await tx
      .selectFrom('service_protection_configs')
      .selectAll()
      .where('service_id', '=', scope.serviceId)
      .executeTakeFirst();
    if (!row) throw new NotFoundException('尚未配置服务数据保护');
    const config = JSON.parse(row.config_json) as Config,
      now = Date.now();
    const active = await jobsQuery(tx, scope.serviceId)
      .select(['j.task_id', 'j.copy_id'])
      .where('j.kind', '=', kind)
      .where('t.status', 'in', runningStatuses)
      .$if(kind === 'VERIFY', (q) => q.where('j.copy_id', '=', selected!))
      .executeTakeFirst();
    if (active) return active.task_id;
    const copyId = kind === 'BACKUP' ? randomUUID() : selected;
    let targets: SshTarget[],
      cleanupIds: string[] = [];
    if (kind === 'BACKUP') targets = [config.source.target, config.storage.target];
    else if (kind === 'VERIFY') {
      if (!config.validation) throw new BadRequestException('请先配置隔离验证数据库');
      const copy = await copyRow(tx, scope.serviceId, selected!);
      if (copy.status !== 'AVAILABLE') throw new ConflictException('副本已删除或正在清理');
      targets = [
        config.source.target,
        originalVault(copy, config.storage).target,
        config.validation.target,
      ];
    } else {
      const eligible = await removable(tx, scope.serviceId, config.retentionDays, now);
      if (trigger === 'RETENTION' && !eligible.length) return null;
      cleanupIds = eligible.map((c) => c.id);
      targets = eligible.length
        ? eligible.map((c) => originalVault(c, config.storage).target)
        : [config.storage.target];
    }
    const unique = [...new Map(targets.map((t) => [t.id, t])).values()];
    const taskId = await this.tasks.createInTransaction(
      tx,
      {
        type: 'SERVICE_PROTECTION',
        name: names[kind],
        scope: { projectId: scope.projectId, serviceId: scope.serviceId },
        payload: {
          serviceProtection: { action: kind, trigger, copyId },
          targets: unique,
          steps: [],
          strategy: 'PARALLEL',
          maxParallel: unique.length,
          failurePolicy: 'STOP',
          timeout: 3600,
        },
      },
      userId,
    );
    const snapshot: JobSnapshot = { config, cleanupIds, trigger };
    await tx
      .insertInto('service_protection_jobs')
      .values({
        task_id: taskId,
        service_id: scope.serviceId,
        kind,
        copy_id: copyId,
        snapshot_json: JSON.stringify(snapshot),
        created_at: now,
        error_code: null,
        verified_database: null,
        verified_at: null,
        validation_server_id: kind === 'VERIFY' ? config.validation!.target.id : null,
      })
      .execute();
    await this.audit.record(
      userId,
      'service-protection.queue',
      'service',
      scope.serviceId,
      { taskId, kind, trigger, copyId },
      tx,
    );
    return taskId;
  }

  async scheduleDue(now = Date.now()) {
    const db = this.database.db;
    // Look up only active services on the two due indexes. Keep the cycle bounded.
    for (const field of ['next_at', 'cleanup_at'] as const) {
      const due = await db
        .selectFrom('service_protection_configs as c')
        .innerJoin('services as s', 's.id', 'c.service_id')
        .innerJoin('projects as p', 'p.id', 'c.project_id')
        .select(['c.project_id', 'c.service_id', 'c.revision', 'c.next_at', 'c.cleanup_at'])
        .where('s.archived_at', 'is', null)
        .where('p.deleted_at', 'is', null)
        .where(field, '<=', now)
        .orderBy(field)
        .orderBy('c.service_id')
        .limit(16)
        .execute();
      for (const record of due) {
        const scope = { projectId: record.project_id, serviceId: record.service_id };
        try {
          await db.transaction().execute(async (tx) => {
            await lockScope(tx, scope);
            const plan = await tx
              .selectFrom('service_protection_configs')
              .selectAll()
              .where('service_id', '=', scope.serviceId)
              .executeTakeFirst();
            if (
              !plan ||
              plan.revision !== record.revision ||
              plan[field] !== record[field] ||
              plan[field] === null ||
              plan[field]! > now
            )
              return;
            const config = JSON.parse(plan.config_json) as Config;
            const next =
              field === 'next_at' ? nextSchedule(config.cron, config.timeZone, now) : now + day;
            await tx
              .updateTable('service_protection_configs')
              .set({ [field]: next })
              .where('service_id', '=', scope.serviceId)
              .execute();
            await this.enqueue(
              tx,
              scope,
              field === 'next_at' ? 'BACKUP' : 'CLEANUP',
              null,
              plan.owner_id,
              field === 'next_at' ? 'SCHEDULED' : 'RETENTION',
            );
          });
        } catch {
          // Defer only this unchanged occurrence so one stale plan cannot starve the next page.
          await db
            .updateTable('service_protection_configs')
            .set({ [field]: now + 60_000 })
            .where('service_id', '=', scope.serviceId)
            .where('revision', '=', record.revision)
            .where(field, '=', record[field]!)
            .execute();
          this.logger.warn({
            event: 'service-protection.schedule-retry',
            serviceId: scope.serviceId,
            field,
          });
        }
      }
    }
  }

  private async execute(task: TaskRecord, ctx: TaskExecutionContext) {
    const db = this.database.db;
    const job = await db
      .selectFrom('service_protection_jobs as j')
      .innerJoin('tasks as t', 't.id', 'j.task_id')
      .selectAll('j')
      .select(['t.created_by', 't.project_id'])
      .where('j.task_id', '=', task.id)
      .executeTakeFirstOrThrow();
    const scope = { projectId: job.project_id!, serviceId: job.service_id };
    const snapshot = JSON.parse(job.snapshot_json) as JobSnapshot,
      config = snapshot.config;
    const targets = task.payload.targets;
    const targetRows = await ctx.startTargetsTogether!(targets.map((t) => t.id));
    const persist = async <T>(fn: (tx: Tx) => Promise<T>) =>
      db.transaction().execute(async (tx) => {
        if (!ctx.leaseOwner || !(await lockTaskLease(tx, task.id, ctx.leaseOwner)))
          throw new TaskLeaseUnavailableError();
        await lockScope(tx, scope);
        return fn(tx);
      });
    const enter = async (stage: ProtectionStage) => {
      await persist((tx) =>
        this.audit.record(
          job.created_by,
          'service-protection.stage',
          'service',
          scope.serviceId,
          { taskId: task.id, copyId: job.copy_id, stage },
          tx,
        ),
      );
      ctx.log(stage + '\n');
    };
    let errorCode: string | null = 'AUTHORIZATION_CHANGED';
    try {
      const actor = await db
        .selectFrom('users')
        .select('id')
        .where('id', '=', job.created_by)
        .where('status', '=', 'ACTIVE')
        .where('role', 'in', ['ADMIN', 'OPERATOR'])
        .executeTakeFirst();
      if (!actor) throw new Error();
      await assertScope(db, scope);
      // A cleanup can span several historical vault identities. Check the exact
      // target for each copy before claiming it below.
      const automatic = snapshot.trigger !== 'MANUAL';
      if (job.kind !== 'CLEANUP' || !snapshot.cleanupIds.length) {
        for (const target of targets)
          if (!identityMatches(target, await hostIdentity(db, target.id, automatic)))
            throw new Error();
      }
      const endpoints =
        job.kind === 'BACKUP'
          ? [config.source]
          : job.kind === 'VERIFY'
            ? [config.source, config.validation!]
            : [];
      for (const p of endpoints)
        if (p.credentialNonce !== (await pgIdentity(db, p.credentialId))) throw new Error();
      errorCode =
        job.kind === 'BACKUP'
          ? 'BACKUP_FAILED'
          : job.kind === 'VERIFY'
            ? 'RESTORE_FAILED'
            : 'CLEANUP_FAILED';
      if (job.kind === 'BACKUP') {
        const copy = await this.engine.backup(
          job.copy_id!,
          config.source,
          config.storage,
          ctx.signal,
          enter,
        );
        await persist(async (tx) => {
          await tx
            .insertInto('service_protection_copies')
            .values({
              id: job.copy_id!,
              service_id: scope.serviceId,
              task_id: task.id,
              created_at: Date.now(),
              source_server_id: config.source.target.id,
              source_database: config.source.database,
              storage_server_id: config.storage.target.id,
              physical_json: JSON.stringify(copy),
              vault_json: JSON.stringify(config.storage),
              pinned: 0,
              status: 'AVAILABLE',
              last_verified_at: null,
              delete_task_id: null,
            })
            .execute();
          await tx
            .updateTable('service_protection_configs')
            .set({ cleanup_at: Date.now() })
            .where('service_id', '=', scope.serviceId)
            .execute();
        });
      } else if (job.kind === 'VERIFY') {
        const row = await copyRow(db, scope.serviceId, job.copy_id!);
        if (row.status !== 'AVAILABLE') throw new Error();
        const vault = originalVault(row, config.storage);
        const archive = registeredArchive(row, vault.target.id);
        if (!archive) throw new ProtectionEngineError('INTEGRITY_FAILED');
        const result = await this.engine.verify(
          archive,
          vault,
          config.validation!,
          config.check,
          config.source,
          ctx.signal,
          enter,
        );
        const now = Date.now();
        await persist(async (tx) => {
          await tx
            .updateTable('service_protection_jobs')
            .set({ verified_database: result.database, verified_at: now })
            .where('task_id', '=', task.id)
            .execute();
        });
      } else {
        let firstFailure: ProtectionEngineError | undefined;
        for (const id of snapshot.cleanupIds) {
          const victim = await persist(async (tx) => {
            const [item] = await removable(tx, scope.serviceId, config.retentionDays, Date.now(), [
              id,
            ]);
            if (!item) return;
            const vault = originalVault(item, config.storage);
            const enrolled = await hostIdentity(tx, vault.target.id, automatic).catch((error) => {
              if (error instanceof ConflictException) return null;
              throw error;
            });
            const authorized = !!enrolled && identityMatches(vault.target, enrolled);
            const archive = registeredArchive(item, vault.target.id);
            await tx
              .updateTable('service_protection_copies')
              .set({
                ...(authorized && archive && { status: 'DELETING' }),
                delete_task_id: task.id,
              })
              .where('id', '=', id)
              .execute();
            return { archive, vault, authorized };
          });
          if (!victim) continue;
          try {
            if (!victim.authorized) throw new ProtectionEngineError('AUTHORIZATION_CHANGED');
            if (!victim.archive) throw new ProtectionEngineError('INTEGRITY_FAILED');
            await this.engine.remove(victim.archive, victim.vault, ctx.signal);
          } catch (error) {
            if (ctx.signal.aborted) throw new TaskLeaseUnavailableError();
            const failure =
              error instanceof ProtectionEngineError
                ? error
                : new ProtectionEngineError('CLEANUP_FAILED');
            firstFailure ??= failure;
            await persist((tx) =>
              this.audit.record(
                job.created_by,
                'service-protection.delete-copy-failed',
                'service',
                scope.serviceId,
                { taskId: task.id, copyId: id, errorCode: failure.code },
                tx,
              ),
            );
            continue;
          }
          await persist(async (tx) => {
            await tx
              .updateTable('service_protection_copies')
              .set({ status: 'DELETED' })
              .where('id', '=', id)
              .where('delete_task_id', '=', task.id)
              .execute();
            await this.audit.record(
              job.created_by,
              'service-protection.delete-copy',
              'service',
              scope.serviceId,
              { taskId: task.id, copyId: id },
              tx,
            );
          });
        }
        if (snapshot.cleanupIds.length === cleanupBatchSize) {
          // Continue draining a backlog. Let another attempt handle inaccessible files later.
          await persist((tx) =>
            tx
              .updateTable('service_protection_configs')
              .set({ cleanup_at: Date.now() + (firstFailure ? 60_000 : 0) })
              .where('service_id', '=', scope.serviceId)
              .execute(),
          );
        }
        if (firstFailure) throw firstFailure;
      }
      errorCode = null;
    } catch (e) {
      if (e instanceof TaskLeaseUnavailableError) throw e;
      if (e instanceof ProtectionEngineError && safeErrors.has(e.code)) errorCode = e.code;
    }
    await persist(async (tx) => {
      await tx
        .updateTable('service_protection_jobs')
        .set({ error_code: errorCode })
        .where('task_id', '=', task.id)
        .execute();
      await this.audit.record(
        job.created_by,
        'service-protection.result',
        'service',
        scope.serviceId,
        { kind: job.kind, taskId: task.id, copyId: job.copy_id, errorCode },
        tx,
      );
    });
    for (const id of targetRows.values())
      await ctx.finishTarget(
        id,
        errorCode ? 'FAILED' : 'SUCCESS',
        errorCode ? 1 : 0,
        errorCode ?? undefined,
      );
  }
}
