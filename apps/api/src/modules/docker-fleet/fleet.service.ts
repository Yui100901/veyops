import {
  BadRequestException,
  ConflictException,
  ForbiddenException,
  Injectable,
  NotFoundException,
} from '@nestjs/common';
import { randomUUID } from 'node:crypto';
import { DatabaseService } from '../../core/database/database.service';
import type { FleetSchema } from '../../core/database/docker-fleet';
import { SshService, type SshTarget } from '../../infrastructure/ssh/ssh.service';
import { DockerSessionLimits } from '../../infrastructure/docker/session-limits';
import type { DockerEngine } from '../../infrastructure/docker/engine';
import { hash } from '../../infrastructure/docker/app-transfer/types';
import {
  fleetInventory,
  checkReclamation,
  reclaim,
  type FleetResource,
} from '../../infrastructure/docker/fleet-inventory';
import { RegistriesService } from '../registries/registries.service';
import { ServersService } from '../servers/servers.service';
import { TasksService } from '../tasks/tasks.service';
import { TaskHandlerRegistry } from '../tasks/task-handler.registry';
import { lockTaskLease } from '../tasks/task-lease';
import type { TaskExecutionContext, TaskRecord } from '../tasks/tasks.types';
import { AuditService } from '../audit/audit.service';
import { ImageInventoryService } from '../images/image-inventory.service';
import { withImageLock } from '../images/locked-engine';
import { readImageExport, saveImageExport } from '../images/image-export-file';
import { sources, destination, syncPreview, syncItem, type SyncItem } from './sync';
import { setPlan, exportSet } from './image-set';
import { FleetProtection } from './protection';
type Item = FleetSchema['docker_fleet_items'];
export interface FleetInput {
  kind: 'SYNC' | 'CLEAN' | 'EXPORT';
  servers: string[];
  refs: string[];
  platform: string;
  prefix: string;
  replace: boolean;
  sourceRegistry?: string;
  targetRegistry?: string;
  separate: boolean;
}
type Plan = SyncItem | FleetResource | Awaited<ReturnType<typeof setPlan>>;
const inactive = [
  'SUCCESS',
  'FAILED',
  'CANCELLED',
  'TIMED_OUT',
  'PARTIAL_FAILED',
  'NEEDS_ATTENTION',
  'SKIPPED',
];
function receiptStatus(status: string, task: string | null) {
  return task && inactive.includes(task) && ['QUEUED', 'RUNNING'].includes(status)
    ? 'UNKNOWN'
    : status;
}
const safeError = (e: unknown) =>
  e instanceof Error &&
  e.message.length < 380 &&
  !/[\r\n]|https?:\/\/|password=|token=/i.test(e.message)
    ? e.message
    : '资源不可读或连接中断';
const endpoint = (s: SshTarget) =>
  hash([
    s.id,
    s.host,
    s.port,
    s.username,
    s.hostKeyFingerprint,
    s.dockerSocketPath,
    s.credentialId,
    s.credentialNonce,
  ]);
@Injectable()
export class DockerFleet {
  private readonly registriesLimit = new DockerSessionLimits(8, 2);
  constructor(
    private readonly store: DatabaseService,
    private readonly ssh: SshService,
    private readonly servers: ServersService,
    private readonly registries: RegistriesService,
    private readonly protections: FleetProtection,
    private readonly inventory: ImageInventoryService,
    private readonly tasks: TasksService,
    private readonly handlers: TaskHandlerRegistry,
    private readonly audit: AuditService,
  ) {}
  onModuleInit() {
    this.handlers.register({ type: 'DOCKER_FLEET', execute: (t, c) => this.work(t, c) });
  }
  async list() {
    return this.store.db
      .selectFrom('docker_fleet_batches')
      .select(['id', 'kind', 'created_at', 'attempt'])
      .orderBy('created_at', 'desc')
      .limit(60)
      .execute();
  }
  async detail(id: string) {
    const batch = await this.store.db
      .selectFrom('docker_fleet_batches')
      .selectAll()
      .where('id', '=', id)
      .executeTakeFirst();
    if (!batch) throw new NotFoundException('批次不存在');
    const rows = await this.store.db
      .selectFrom('docker_fleet_items as i')
      .leftJoin('tasks as t', 't.id', 'i.task_id')
      .selectAll('i')
      .select('t.status as taskStatus')
      .where('batch_id', '=', id)
      .orderBy('i.server_id')
      .orderBy('i.name')
      .execute();
    return {
      id,
      kind: batch.kind,
      attempt: batch.attempt,
      expiresAt: batch.expires_at,
      items: rows.map(({ plan, ...r }) => ({
        ...r,
        status: receiptStatus(r.status, r.taskStatus),
        resource: JSON.parse(plan).value,
      })),
    };
  }
  private async scan(e: DockerEngine, server: string) {
    return this.protections.annotate(server, await fleetInventory(e));
  }
  async preview(input: FleetInput, actor: string) {
    if (input.kind !== 'CLEAN' && !input.refs.length) throw new BadRequestException('请选择镜像');
    if (input.kind === 'SYNC' && !input.sourceRegistry)
      throw new BadRequestException('请选择源 Registry');
    if (input.kind === 'SYNC' && input.targetRegistry && input.servers.length !== 1)
      throw new BadRequestException('推送同一目标私库只需选择一台中转服务器');
    const refs = input.kind === 'SYNC' ? sources(input.refs) : [];
    if (input.kind === 'SYNC') refs.forEach((r) => destination(r, input.prefix));
    const targets = await this.servers.snapshot(input.servers, this.store.db, 'SSH'),
      batch = randomUUID(),
      rows: Item[] = [];
    const from =
        input.kind === 'SYNC' ? await this.registries.connection(input.sourceRegistry!) : undefined,
      to =
        input.kind === 'SYNC' && input.targetRegistry
          ? await this.registries.connection(input.targetRegistry)
          : undefined;
    const signal = AbortSignal.timeout(150000);
    for (let k = 0; k < targets.length; k += 3)
      await Promise.all(
        targets.slice(k, k + 3).map(async (t) => {
          const row = (
            name: string,
            kind: string,
            value: Plan | null,
            msg: string,
            status = 'READY',
          ) =>
            rows.push({
              id: randomUUID(),
              batch_id: batch,
              server_id: t.id,
              name,
              item_kind: kind,
              plan: JSON.stringify({ endpoint: endpoint(t), value }),
              status,
              message: msg,
              digest: null,
              task_id: null,
              attempt: 0,
              observed_at: Date.now(),
            });
          try {
            await this.ssh.withDocker(t, { timeout: 120, signal }, async (e) => {
              if (input.kind === 'CLEAN') {
                for (const r of await this.scan(e, t.id))
                  row(
                    r.name,
                    r.kind,
                    r,
                    r.refs.join('、') || '可勾选回收',
                    r.refs.length ? 'PROTECTED' : 'READY',
                  );
              } else if (input.kind === 'EXPORT') {
                for (const group of input.separate ? input.refs.map((r) => [r]) : [input.refs]) {
                  try {
                    const p = await setPlan(e, group);
                    row(group.join('、'), 'set', p, '导出 gzip Docker-save');
                  } catch (err) {
                    row(group.join('、'), 'set', null, safeError(err), 'BLOCKED');
                  }
                }
              } else
                for (const source of refs) {
                  const name = source.repository + ':' + source.tag;
                  try {
                    const p = await this.registriesLimit.run(
                      [from!.address, ...(to ? [to.address] : [])],
                      signal,
                      () =>
                        syncPreview(
                          e,
                          from!,
                          to,
                          source,
                          destination(source, input.prefix),
                          input.platform,
                          input.replace,
                          signal,
                        ),
                    );
                    row(
                      name,
                      'sync',
                      p,
                      p.previousLocal === p.config && (!p.push || p.previousRemote === p.manifest)
                        ? '已存在，执行时复核'
                        : '拉取指定平台并打标' + (to ? '，推送私库' : ''),
                    );
                  } catch (err) {
                    row(name, 'sync', null, safeError(err), 'BLOCKED');
                  }
                }
            });
          } catch (err) {
            row(t.name, 'host', null, safeError(err), 'BLOCKED');
          }
        }),
      );
    if (rows.length > 5000) throw new BadRequestException('候选超过 5000 项，请减少服务器数量');
    const at = Date.now();
    await this.store.db.transaction().execute(async (tx) => {
      await tx
        .deleteFrom('docker_fleet_batches')
        .where('attempt', '=', 0)
        .where('expires_at', '<', at)
        .execute();
      await tx
        .insertInto('docker_fleet_batches')
        .values({
          id: batch,
          kind: input.kind,
          actor,
          options: JSON.stringify(input),
          created_at: at,
          expires_at: at + 600000,
          attempt: 0,
        })
        .execute();
      for (let i = 0; i < rows.length; i += 40)
        await tx
          .insertInto('docker_fleet_items')
          .values(rows.slice(i, i + 40))
          .execute();
    });
    return this.detail(batch);
  }
  async confirm(
    id: string,
    selected: string[],
    expected: number,
    volumes: boolean,
    actor: string,
    admin: boolean,
    failedOnly = false,
  ) {
    return this.store.db.transaction().execute(async (tx) => {
      const p = await tx
        .updateTable('docker_fleet_batches')
        .set((eb) => ({ attempt: eb.ref('attempt') }))
        .where('id', '=', id)
        .returningAll()
        .executeTakeFirstOrThrow();
      if (p.actor !== actor && !admin) throw new ForbiddenException();
      if (p.kind === 'CLEAN' && !admin) throw new ForbiddenException();
      if (p.attempt === expected + 1) {
        const audit = await tx
          .selectFrom('audit_logs')
          .select('details_json')
          .where('resource_id', '=', id)
          .where('resource_type', '=', 'docker-fleet')
          .where('action', '=', 'docker.fleet.confirm')
          .orderBy('created_at', 'desc')
          .orderBy('id', 'desc')
          .executeTakeFirst();
        const last = audit?.details_json && JSON.parse(audit.details_json);
        if (
          last?.attempt === p.attempt &&
          last.volumes === volumes &&
          (last.failedOnly ?? false) === failedOnly &&
          Array.isArray(last.selected) &&
          JSON.stringify(last.selected.sort()) === JSON.stringify([...selected].sort())
        )
          return { id, attempt: p.attempt };
        throw new ConflictException('该轮已确认，请刷新批次记录');
      }
      if (
        p.attempt !== expected ||
        (!p.attempt && Date.now() > p.expires_at) ||
        (p.kind === 'CLEAN' && p.attempt) ||
        (failedOnly && !p.attempt)
      )
        throw new ConflictException('请根据最新记录重新预检');
      const items = await tx
        .selectFrom('docker_fleet_items as i')
        .leftJoin('tasks as t', 't.id', 'i.task_id')
        .selectAll('i')
        .select('t.status as taskStatus')
        .where('i.batch_id', '=', id)
        .where('i.id', 'in', selected)
        .execute();
      if (
        items.length !== selected.length ||
        items.some(
          (i) =>
            i.status === 'BLOCKED' || i.status === 'PROTECTED' || (p.attempt > 0 && !i.task_id),
        )
      )
        throw new BadRequestException('只能选择本次预检通过的项目；续跑仅限此前已确认项');
      if (
        failedOnly &&
        items.some(
          (i) =>
            !i.taskStatus ||
            !inactive.includes(i.taskStatus) ||
            !['FAILED', 'UNKNOWN'].includes(receiptStatus(i.status, i.taskStatus)),
        )
      )
        throw new ConflictException('所选项中有未失败或尚未结束的任务');
      if (items.some((i) => i.item_kind === 'volume') && !volumes)
        throw new BadRequestException('须单独确认永久删除所选卷内文件');
      if (
        p.attempt &&
        (await tx
          .selectFrom('docker_fleet_items as i')
          .innerJoin('tasks as t', 't.id', 'i.task_id')
          .select('t.id')
          .where('i.batch_id', '=', id)
          .where('t.status', 'not in', inactive)
          .executeTakeFirst())
      )
        throw new ConflictException('上一轮还有任务正在运行');
      const attempt = p.attempt + 1;
      for (const i of items) {
        if (p.kind === 'EXPORT' && i.status === 'DONE') continue;
        const targets = await this.servers.snapshot([i.server_id], tx, 'SSH');
        if (endpoint(targets[0]) !== JSON.parse(i.plan).endpoint)
          throw new ConflictException('服务器已变化，请重新预检');
        const taskId = await this.tasks.createInTransaction(
          tx,
          {
            type: 'DOCKER_FLEET',
            name:
              { SYNC: '镜像同步', CLEAN: '回收资源', EXPORT: '离线镜像集' }[p.kind] +
              ' · ' +
              i.name.slice(0, 80),
            idempotencyKey: 'fleet:' + i.id + ':' + attempt,
            payload: {
              fleetItemId: i.id,
              targets,
              steps: [],
              strategy: 'SEQUENTIAL',
              maxParallel: 1,
              failurePolicy: 'STOP',
              timeout: 1800,
            },
          },
          actor,
        );
        await tx
          .updateTable('docker_fleet_items')
          .set({ attempt, task_id: taskId, status: 'QUEUED', message: '已排队' })
          .where('id', '=', i.id)
          .execute();
      }
      await tx.updateTable('docker_fleet_batches').set({ attempt }).where('id', '=', id).execute();
      await this.audit.record(
        actor,
        'docker.fleet.confirm',
        'docker-fleet',
        id,
        { attempt, selected, volumes, failedOnly },
        tx,
      );
      return { id, attempt };
    });
  }
  async pin(item: string, pin: boolean, user: string) {
    const i = await this.store.db
      .selectFrom('docker_fleet_items')
      .selectAll()
      .where('id', '=', item)
      .executeTakeFirstOrThrow();
    if (!['volume', 'image'].includes(i.item_kind)) throw new BadRequestException('资源类型无效');
    const s = JSON.parse(i.plan),
      p = s.value as FleetResource;
    const [t] = await this.servers.snapshot([i.server_id], this.store.db, 'SSH');
    if (endpoint(t) !== s.endpoint) throw new ConflictException('服务器已变化');
    return withImageLock(this.ssh, t, AbortSignal.timeout(45000), async (e) => {
      if (!(await fleetInventory(e)).some((r) => r.identity === p.identity))
        throw new ConflictException('资源身份已变化');
      await this.store.db.transaction().execute(async (tx) => {
        if (pin)
          await tx
            .insertInto('docker_fleet_pins')
            .values({
              engine_id: p.engine,
              kind: p.kind,
              name: p.name,
              actor: user,
              created_at: Date.now(),
            })
            .onConflict((c) => c.columns(['engine_id', 'kind', 'name']).doNothing())
            .execute();
        else
          await tx
            .deleteFrom('docker_fleet_pins')
            .where('engine_id', '=', p.engine)
            .where('kind', '=', p.kind)
            .where('name', '=', p.name)
            .execute();
        await this.audit.record(
          user,
          pin ? 'docker.fleet.pin' : 'docker.fleet.unpin',
          p.kind,
          p.name,
          { server: i.server_id },
          tx,
        );
      });
    });
  }
  async download(item: string, actor: string, admin: boolean) {
    const i = await this.store.db
      .selectFrom('docker_fleet_items as i')
      .innerJoin('tasks as t', 't.id', 'i.task_id')
      .select([
        'i.status',
        'i.task_id',
        'i.item_kind',
        't.status as taskStatus',
        't.log_file_key',
        't.created_by',
      ])
      .where('i.id', '=', item)
      .executeTakeFirst();
    if (
      !i ||
      i.item_kind !== 'set' ||
      i.status !== 'DONE' ||
      i.taskStatus !== 'SUCCESS' ||
      !i.task_id
    )
      throw new NotFoundException();
    if (!admin && actor !== i.created_by) throw new ForbiddenException();
    return readImageExport(i.task_id, i.log_file_key, 'images-' + item + '.tar.gz');
  }
  private async work(task: TaskRecord, ctx: TaskExecutionContext) {
    const db = this.store.db,
      i = await db
        .selectFrom('docker_fleet_items')
        .selectAll()
        .where('id', '=', task.payload.fleetItemId!)
        .where('task_id', '=', task.id)
        .executeTakeFirstOrThrow();
    const batch = await db
        .selectFrom('docker_fleet_batches')
        .selectAll()
        .where('id', '=', i.batch_id)
        .executeTakeFirstOrThrow(),
      input = JSON.parse(batch.options) as FleetInput,
      snapshot = JSON.parse(i.plan),
      target = await ctx.startTarget(i.server_id);
    const persist = async (status: string, message: string, digest?: string) =>
      db.transaction().execute(async (tx) => {
        if (!ctx.leaseOwner || !(await lockTaskLease(tx, task.id, ctx.leaseOwner)))
          throw Error('任务租约已失效');
        await tx
          .updateTable('docker_fleet_items')
          .set({ status, message, ...(digest && { digest }), observed_at: Date.now() })
          .where('id', '=', i.id)
          .where('task_id', '=', task.id)
          .execute();
        if (status !== 'RUNNING')
          await this.audit.record(
            batch.actor,
            'docker.fleet.result',
            i.item_kind,
            i.name,
            { status, batchId: batch.id, taskId: task.id, server: i.server_id, message },
            tx,
          );
      });
    try {
      await persist('RUNNING', '正在复查');
      const [t] = await this.servers.snapshot([i.server_id], db, 'SSH');
      if (endpoint(t) !== snapshot.endpoint) throw Error('目标连接已变化');
      const s = AbortSignal.any([ctx.signal, AbortSignal.timeout(1800000)]);
      let status = 'DONE',
        msg = '',
        digest: string | undefined;
      if (input.kind === 'SYNC') {
        const p = snapshot.value as SyncItem,
          from = await this.registries.connection(input.sourceRegistry!),
          to = input.targetRegistry
            ? await this.registries.connection(input.targetRegistry)
            : undefined;
        const run = () =>
          withImageLock(this.ssh, t, s, async (e) => {
            return syncItem(e, p, from, to, s, i.digest ?? undefined, (ref) =>
              this.inventory.assertTagWritable(t.id, ref),
            );
          });
        const limits = [...new Set([from.address, ...(to ? [to.address] : [])])].sort();
        const ret = await this.registriesLimit.run(limits, s, run);
        digest = ret.digest;
        msg = ret.skipped ? '已复核，无需重复传输' : '同步完成并复核摘要';
      } else if (input.kind === 'EXPORT') {
        const taskRow = await db
          .selectFrom('tasks')
          .select('log_file_key')
          .where('id', '=', task.id)
          .executeTakeFirstOrThrow();
        await saveImageExport(task.id, taskRow.log_file_key, async (path) => {
          const receipt = await this.ssh.withDocker(t, { timeout: 1800, signal: s }, (e) =>
            exportSet(e, snapshot.value, path),
          );
          digest = receipt.sha256;
          msg = '已校验 ' + receipt.bytes + ' 字节';
        });
      } else {
        const p = snapshot.value as FleetResource;
        let dispatched = false;
        const readback = () =>
          this.ssh
            .withDocker(t, { timeout: 20, signal: AbortSignal.timeout(20000) }, (e) =>
              checkReclamation(e, p),
            )
            .catch(() => ({ status: 'UNKNOWN', message: '连接中断，无法确认，本项仅可重新预检' }));
        let result;
        try {
          result = await withImageLock(this.ssh, t, s, async (e) => {
            const candidates = await this.scan(e, t.id);
            const current = candidates.find((r) => r.kind === p.kind && r.name === p.name);
            s.throwIfAborted();
            dispatched = true;
            return reclaim(e, p, current);
          });
          if (result.status === 'UNKNOWN') result = await readback();
        } catch (error) {
          if (!dispatched) throw error;
          result = await readback();
        }
        status = result.status;
        msg = result.message;
      }
      await persist(status, msg, digest);
      ctx.log(msg + '\n', t.id);
      await ctx.finishTarget(
        target,
        ['DONE', 'ABSENT', 'SKIPPED'].includes(status)
          ? 'SUCCESS'
          : status === 'UNKNOWN'
            ? 'NEEDS_ATTENTION'
            : 'FAILED',
        status === 'DONE' ? 0 : null,
        msg,
      );
    } catch (error) {
      const message = safeError(error);
      if (!ctx.signal.aborted) await persist('FAILED', message);
      ctx.log(message + '\n', i.server_id);
      await ctx.finishTarget(target, ctx.signal.aborted ? 'CANCELLED' : 'FAILED', null, message);
    }
  }
}
