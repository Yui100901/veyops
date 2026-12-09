import {
  DockerManagement,
  immutableRef,
  RecreationError,
  previousName,
  candidateName,
  type RecreationSummary,
  type RecreationReceipt,
} from '../../infrastructure/docker/docker-management.module';
import {
  BadRequestException,
  ConflictException,
  ForbiddenException,
  Injectable,
  NotFoundException,
} from '@nestjs/common';
import { randomUUID } from 'node:crypto';
import { DatabaseService } from '../../core/database/database.service';
import type { RecreationRow, RecreationStatus } from '../../core/database/container-recreations';
import { ServersService } from '../servers/servers.service';
import { AuditService } from '../audit/audit.service';

const previewTTL = 10 * 60_000,
  staleAfter = 6 * 60_000;
function summary(row: RecreationRow): RecreationSummary {
  return JSON.parse(row.summary_json);
}
function receipt(row: RecreationRow): RecreationReceipt {
  return {
    id: row.id,
    summary: summary(row),
    fingerprint: row.fingerprint,
    candidateId: row.candidate_id,
    cutover: !!row.cutover,
    step: row.step,
    updatedAt: row.updated_at,
  };
}
function present(row: RecreationRow) {
  return {
    id: row.id,
    summary: summary(row),
    status: row.status,
    step: row.step,
    candidateId: row.candidate_id,
    backupName: previousName(row.id),
    candidateName: candidateName(row.id),
    message: row.message,
    canRecover:
      (row.status === 'NEEDS_RECOVERY' &&
        (!['CREATING', 'STOPPING'].includes(row.step) || row.updated_at <= Date.now() - 180_000)) ||
      (['RUNNING', 'RESTORING'].includes(row.status) && row.updated_at < Date.now() - staleAfter),
    updatedAt: row.updated_at,
  };
}
function reason(error: unknown, fallback: string) {
  return error instanceof RecreationError ? error.message : fallback;
}
@Injectable()
export class ContainerRecreations {
  constructor(
    private readonly store: DatabaseService,
    private readonly servers: ServersService,
    private readonly docker: DockerManagement,
    private readonly audit: AuditService,
  ) {}
  private get table() {
    return this.store.db.selectFrom('container_recreations').selectAll();
  }
  private async row(server: string, id: string) {
    const row = await this.table
      .where('id', '=', id)
      .where('server_id', '=', server)
      .executeTakeFirst();
    if (!row) throw new NotFoundException('重建记录不存在');
    return row;
  }
  async recent(server: string) {
    // Outstanding recovery points must stay reachable even after many other operations.
    const open = await this.table
      .where('server_id', '=', server)
      .where('status', 'in', ['RUNNING', 'RESTORING', 'NEEDS_RECOVERY'])
      .orderBy('updated_at', 'desc')
      .execute();
    const done = await this.table
      .where('server_id', '=', server)
      .where('status', 'in', ['SUCCEEDED', 'FAILED', 'RESTORED'])
      .orderBy('updated_at', 'desc')
      .limit(20)
      .execute();
    return [...open, ...done].map(present);
  }
  async preview(server: string, id: string, reference: string | undefined, user: string) {
    if (!/^[a-f0-9]{64}$/.test(id) || (reference !== undefined && !immutableRef(reference)))
      throw new BadRequestException('需要完整的容器 ID 和不可变镜像引用');
    const target = await this.servers.get(server);
    const plan = await this.docker.preview(target, id, reference).catch((e) => {
      throw new ConflictException(
        reason(e, '无法读取源容器、镜像、卷或网络，请核对所选引擎和本机镜像'),
      );
    });
    const now = Date.now(),
      db = this.store.db;
    await db
      .deleteFrom('container_recreations')
      .where('status', '=', 'PREVIEW')
      .where('created_at', '<', now - previewTTL)
      .execute();
    const row: RecreationRow = {
      id: randomUUID(),
      server_id: server,
      actor_id: user,
      engine_id: plan.summary.engineId,
      container_id: id,
      candidate_id: null,
      summary_json: JSON.stringify(plan.summary),
      fingerprint: plan.fingerprint,
      status: 'PREVIEW',
      step: 'PREVIEW',
      cutover: 0,
      lease: null,
      message: '',
      created_at: now,
      updated_at: now,
    };
    await db.insertInto('container_recreations').values(row).execute();
    return present(row);
  }
  async execute(server: string, id: string, user: string) {
    const row = await this.row(server, id);
    if (row.actor_id !== user) throw new ForbiddenException('请使用自己生成的预览');
    if (row.status !== 'PREVIEW') return present(row);
    const now = Date.now(),
      lease = randomUUID(),
      signal = AbortSignal.timeout(160_000);
    if (row.created_at <= now - previewTTL) throw new ConflictException('预览已过期，请重新预览');
    const target = await this.servers.get(server);
    let claimed;
    try {
      claimed = await this.store.db.transaction().execute(async (tx) => {
        // Also prevent starting a replacement of a not-yet-committed candidate.
        const owner = await tx
          .selectFrom('container_recreations')
          .select('id')
          .where('engine_id', '=', row.engine_id)
          .where('candidate_id', '=', row.container_id)
          .where('status', 'in', ['RUNNING', 'RESTORING', 'NEEDS_RECOVERY'])
          .executeTakeFirst();
        if (owner) throw new ConflictException('该候选实例仍由另一项重建操作管理');
        const claim = await tx
          .updateTable('container_recreations')
          .set({ status: 'RUNNING', step: 'VALIDATING', updated_at: now, lease })
          .where('id', '=', id)
          .where('status', '=', 'PREVIEW')
          .returning('id')
          .executeTakeFirst();
        if (claim)
          await this.audit.record(
            user,
            'docker.recreation.start',
            'server',
            server,
            { operation: id, original: row.container_id, targetImage: summary(row).targetImage },
            tx,
          );
        return claim;
      });
    } catch (e) {
      if (
        e &&
        typeof e === 'object' &&
        'code' in e &&
        ['23505', 'SQLITE_CONSTRAINT_UNIQUE'].includes(String(e.code))
      )
        throw new ConflictException('该实例已有重建或恢复正在处理');
      throw e;
    }
    if (!claimed) return present(await this.row(server, id));
    let evidence: string;
    try {
      evidence = await this.docker.replace(
        target,
        receipt(row),
        async (p) => {
          const updated = await this.store.db
            .updateTable('container_recreations')
            .set({
              step: p.step,
              updated_at: Date.now(),
              ...(p.candidateId && { candidate_id: p.candidateId }),
              ...(p.cutover && { cutover: 1 }),
            })
            .where('id', '=', id)
            .where('lease', '=', lease)
            .where('status', '=', 'RUNNING')
            .returning('id')
            .executeTakeFirst();
          if (!updated) throw new ConflictException('操作归属已变化');
        },
        signal,
      );
    } catch (e) {
      const latest = await this.row(server, id);
      if (latest.lease !== lease) return present(latest);
      const failure = reason(
        e,
        latest.step === 'STARTING'
          ? '候选未能确认启动，请核对端口占用、挂载和引擎状态'
          : 'Docker 未确认本次操作，请检查引擎连接与资源状态',
      );
      if (['VALIDATING', 'REJECTED'].includes(latest.step))
        return this.finish(latest, lease, 'FAILED', failure, user);
      return this.restore(latest, lease, user, failure);
    }
    return this.finish(await this.row(server, id), lease, 'SUCCEEDED', evidence, user);
  }
  private async finish(
    row: RecreationRow,
    lease: string,
    status: RecreationStatus,
    message: string,
    user: string,
  ) {
    await this.store.db.transaction().execute(async (tx) => {
      const updated = await tx
        .updateTable('container_recreations')
        .set({ status, message, lease: null, updated_at: Date.now() })
        .where('id', '=', row.id)
        .where('lease', '=', lease)
        .returning('id')
        .executeTakeFirst();
      if (updated)
        await this.audit.record(
          user,
          'docker.recreation.result',
          'server',
          row.server_id,
          {
            operation: row.id,
            oldId: row.container_id,
            newId: row.candidate_id,
            status,
            step: row.step,
            message,
          },
          tx,
        );
    });
    return present(await this.row(row.server_id, row.id));
  }
  async recover(server: string, id: string, user: string) {
    const row = await this.row(server, id);
    if (!present(row).canRecover) return present(row);
    return this.restore(
      row,
      row.lease,
      user,
      row.message.split(' · 恢复未完成：')[0] || '上次执行中断',
    );
  }
  private async restore(row: RecreationRow, prior: string | null, user: string, failure: string) {
    const lease = randomUUID(),
      signal = AbortSignal.timeout(90_000);
    const claim = await this.store.db
      .updateTable('container_recreations')
      .set({ status: 'RESTORING', lease, updated_at: Date.now(), message: failure })
      .where('id', '=', row.id)
      .where('status', '=', row.status)
      .where('lease', prior === null ? 'is' : '=', prior)
      .where('updated_at', '=', row.updated_at)
      .returning('id')
      .executeTakeFirst();
    if (!claim) return present(await this.row(row.server_id, row.id));
    let restored: string;
    try {
      restored = await this.docker.restore(
        await this.servers.get(row.server_id),
        receipt(row),
        signal,
        async (candidateId) => {
          const saved = await this.store.db
            .updateTable('container_recreations')
            .set({ candidate_id: candidateId })
            .where('id', '=', row.id)
            .where('lease', '=', lease)
            .returning('id')
            .executeTakeFirst();
          if (!saved) throw new ConflictException('操作归属已变化');
          row = { ...row, candidate_id: candidateId };
        },
      );
    } catch (e) {
      return this.finish(
        row,
        lease,
        'NEEDS_RECOVERY',
        failure +
          ' · 恢复未完成：' +
          reason(e, '原引擎不可达或操作未确认。核对原实例、保留名和候选实例，再次执行恢复。'),
        user,
      );
    }
    return this.finish(row, lease, 'RESTORED', failure + ' · ' + restored, user);
  }
}
