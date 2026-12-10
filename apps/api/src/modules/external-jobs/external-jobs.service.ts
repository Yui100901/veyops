import {
  BadRequestException,
  ConflictException,
  Injectable,
  Logger,
  NotFoundException,
  UnauthorizedException,
  type OnApplicationBootstrap,
  type OnApplicationShutdown,
} from '@nestjs/common';
import { createHash, randomBytes, randomUUID, timingSafeEqual } from 'node:crypto';
import type { Kysely, Transaction } from 'kysely';
import { DatabaseService } from '../../core/database/database.service';
import type { Database } from '../../core/database/schema';
import {
  normalizeScheduleTiming,
  upcomingTimes,
} from '../operation-schedules/operation-schedule-time';
type DB = Kysely<Database>;
type Tx = Transaction<Database>;
type Receipt = {
  result: 'SUCCESS' | 'FAILED';
  runId?: string;
  plannedAt?: number;
  summary?: string;
};
type Config = {
  name: string;
  cron: string;
  timeZone: string;
  graceMinutes: number;
  subscribe: boolean;
};
function times(cron: string, timeZone: string, after: number, limit = 1) {
  return upcomingTimes(
    normalizeScheduleTiming({ type: 'CRON', cron, timeZone }),
    after,
    after,
    limit,
  );
}
function hash(s: string) {
  return createHash('sha256').update(s).digest('hex');
}
function issue() {
  const token = randomBytes(32).toString('base64url');
  return { token, digest: hash(token) };
}
function visible(db: DB) {
  return db
    .selectFrom('external_jobs as j')
    .innerJoin('services as s', 's.id', 'j.service_id')
    .innerJoin('projects as p', 'p.id', 's.project_id')
    .where('p.deleted_at', 'is', null)
    .where('s.archived_at', 'is', null);
}
async function job(db: DB, id: string) {
  const r = await visible(db)
    .selectAll('j')
    .select('s.project_id')
    .where('j.id', '=', id)
    .executeTakeFirst();
  if (!r) throw new NotFoundException('作业不存在');
  return r;
}
type Job = Awaited<ReturnType<typeof job>>;
async function locked(tx: Tx, id: string) {
  await tx
    .updateTable('external_jobs')
    .set((eb) => ({ enabled: eb.ref('enabled') }))
    .where('id', '=', id)
    .execute();
  return job(tx, id);
}
function cycle(db: DB, id: string, due: number) {
  return db
    .selectFrom('external_cycles')
    .selectAll()
    .where('job_id', '=', id)
    .where('due', '=', due);
}
async function ensureCycle(tx: Tx, j: Job, due: number) {
  await tx
    .insertInto('external_cycles')
    .values({
      job_id: j.id,
      due,
      deadline: due + j.grace * 60000,
      state: 'WAITING',
      abnormal_at: null,
      recovered_at: null,
    })
    .onConflict((c) => c.columns(['job_id', 'due']).doNothing())
    .execute();
}
async function notice(
  tx: Tx,
  j: Job,
  due: number,
  kind: 'FAILED' | 'MISSED' | 'RECOVERED',
  at: number,
) {
  const subs = await tx
    .selectFrom('external_subscriptions as s')
    .innerJoin('users as u', 'u.id', 's.user_id')
    .where('s.job_id', '=', j.id)
    .where('u.status', '=', 'ACTIVE')
    .select('u.id')
    .execute();
  for (let i = 0; i < subs.length; i += 50)
    await tx
      .insertInto('operations_notices')
      .values(
        subs.slice(i, i + 50).map((u) => ({
          id: randomUUID(),
          user_id: u.id,
          project_id: j.project_id,
          event_key: j.id + '/' + due + '/' + (kind === 'RECOVERED' ? 'recovery' : 'alert'),
          title: '外部作业' + { FAILED: '执行失败', MISSED: '逾期未报', RECOVERED: '已恢复' }[kind],
          message:
            j.name +
            ' · ' +
            new Intl.DateTimeFormat('zh-CN', {
              timeZone: j.zone,
              dateStyle: 'medium',
              timeStyle: 'short',
            }).format(due) +
            ' ' +
            j.zone,
          href:
            '#/projects/' +
            j.project_id +
            '/services?serviceId=' +
            j.service_id +
            '&panel=external-jobs&job=' +
            j.id,
          level: kind === 'RECOVERED' ? 'NORMAL' : 'FAILURE',
          created_at: at,
          read_at: null,
        })),
      )
      .onConflict((c) => c.columns(['event_key', 'user_id']).doNothing())
      .execute();
}
async function advance(tx: Tx, j: Job, now: number) {
  let due = j.next_due;
  // A restarted worker catches up in bounded transactions; the persisted cursor never skips a slot.
  for (let count = 0; due <= now && count < 32; count++) {
    await ensureCycle(tx, j, due);
    due = times(j.cron, j.zone, due)[0];
  }
  const overdue = await tx
    .selectFrom('external_cycles')
    .select('due')
    .where('job_id', '=', j.id)
    .where('state', '=', 'WAITING')
    .where('deadline', '<=', now)
    .orderBy('due')
    .limit(64)
    .execute();
  for (const c of overdue) {
    await tx
      .updateTable('external_cycles')
      .set((eb) => ({ state: 'MISSED', abnormal_at: eb.ref('deadline') }))
      .where('job_id', '=', j.id)
      .where('due', '=', c.due)
      .execute();
    await notice(tx, j, c.due, 'MISSED', now);
  }
  const pending = await tx
    .selectFrom('external_cycles')
    .select((eb) => eb.fn.min('deadline').as('at'))
    .where('job_id', '=', j.id)
    .where('state', '=', 'WAITING')
    .executeTakeFirst();
  await tx
    .updateTable('external_jobs')
    .set({ next_due: due, wake_at: Math.min(due, pending?.at ?? due) })
    .where('id', '=', j.id)
    .execute();
  return due;
}
async function apply(tx: Tx, j: Job, due: number, r: Receipt, received: number) {
  const c = await cycle(tx, j.id, due).executeTakeFirstOrThrow();
  if (['SUCCESS', 'RECOVERED', 'PAUSED'].includes(c.state)) return;
  const update = tx
    .updateTable('external_cycles')
    .where('job_id', '=', j.id)
    .where('due', '=', due);
  let abnormalAt = c.abnormal_at;
  if (abnormalAt === null && received >= c.deadline) {
    abnormalAt = c.deadline;
    await notice(tx, j, due, 'MISSED', received);
  }
  if (r.result === 'FAILED') {
    await update.set({ state: 'FAILED', abnormal_at: abnormalAt ?? received }).execute();
    if (abnormalAt === null) await notice(tx, j, due, 'FAILED', received);
  } else {
    const late = abnormalAt !== null;
    await update
      .set({
        abnormal_at: abnormalAt,
        state: late ? 'RECOVERED' : 'SUCCESS',
        recovered_at: late ? received : null,
      })
      .execute();
    if (late) await notice(tx, j, due, 'RECOVERED', received);
  }
}
@Injectable()
export class ExternalJobs implements OnApplicationBootstrap, OnApplicationShutdown {
  private timer?: NodeJS.Timeout;
  private running = false;
  constructor(private readonly store: DatabaseService) {}
  onApplicationBootstrap() {
    const goOwnsJobs =
      process.env.TASK_EXECUTOR === 'go' &&
      process.env.GO_CONTROL_MODULES?.split(',').some((entry) => entry.trim() === 'external-jobs');
    if (process.env.WORKER_ENABLED !== 'false' && !goOwnsJobs) this.start();
  }
  start() {
    if (this.timer) return;
    this.timer = setInterval(
      () => void this.tick().catch(() => Logger.error('外部作业周期检查失败', 'ExternalJobs')),
      15_000,
    );
    this.timer.unref();
  }
  onApplicationShutdown() {
    clearInterval(this.timer);
  }
  async tick(now = Date.now()) {
    if (this.running) return;
    this.running = true;
    try {
      const jobs = await visible(this.store.db)
        .where('j.enabled', '=', 1)
        .where('j.wake_at', '<=', now)
        .orderBy('j.wake_at')
        .orderBy('j.id')
        .select('j.id')
        .limit(32)
        .execute();
      for (const item of jobs)
        await this.store.db.transaction().execute(async (tx) => {
          const j = await locked(tx, item.id);
          if (j.enabled && j.wake_at <= now) await advance(tx, j, now);
        });
    } finally {
      this.running = false;
    }
  }
  preview(cron: string, zone: string, now = Date.now()) {
    return times(cron, zone, now, 3);
  }
  async create(service: string, input: Config, user: string, now = Date.now()) {
    const name = input.name.trim();
    if (!name) throw new BadRequestException('请填写作业名');
    const due = this.preview(input.cron, input.timeZone, now)[0],
      id = randomUUID(),
      key = issue();
    await this.store.db.transaction().execute(async (tx) => {
      const s = await tx
        .selectFrom('services as s')
        .innerJoin('projects as p', 'p.id', 's.project_id')
        .where('s.id', '=', service)
        .where('s.archived_at', 'is', null)
        .where('p.deleted_at', 'is', null)
        .select('s.id')
        .executeTakeFirst();
      if (!s) throw new NotFoundException('服务不可用');
      await tx
        .insertInto('external_jobs')
        .values({
          id,
          name,
          cron: input.cron,
          zone: input.timeZone,
          service_id: service,
          grace: input.graceMinutes,
          enabled: 1,
          next_due: due,
          wake_at: due,
          digest: key.digest,
          last_received: null,
          last_success: null,
        })
        .execute();
      if (input.subscribe)
        await tx
          .insertInto('external_subscriptions')
          .values({ job_id: id, user_id: user })
          .execute();
    });
    return { id, token: key.token };
  }
  async configure(
    id: string,
    action: 'pause' | 'resume' | 'rotate' | 'revoke' | 'subscribe' | 'unsubscribe',
    user: string,
    now = Date.now(),
  ) {
    return this.store.db.transaction().execute(async (tx) => {
      const j = await locked(tx, id),
        update = tx.updateTable('external_jobs').where('id', '=', id);
      if (action === 'subscribe')
        await tx
          .insertInto('external_subscriptions')
          .values({ job_id: id, user_id: user })
          .onConflict((c) => c.columns(['job_id', 'user_id']).doNothing())
          .execute();
      if (action === 'unsubscribe')
        await tx
          .deleteFrom('external_subscriptions')
          .where('job_id', '=', id)
          .where('user_id', '=', user)
          .execute();
      if (action === 'pause' && j.enabled) {
        await update.set({ enabled: 0 }).execute();
        await tx
          .updateTable('external_cycles')
          .set({ state: 'PAUSED' })
          .where('job_id', '=', id)
          .where('state', '=', 'WAITING')
          .execute();
      }
      if (action === 'resume' && !j.enabled) {
        const due = times(j.cron, j.zone, now)[0];
        await tx
          .updateTable('external_cycles')
          .set({ state: 'WAITING' })
          .where('job_id', '=', id)
          .where('due', '=', due)
          .where('state', '=', 'PAUSED')
          .execute();
        await update.set({ enabled: 1, next_due: due, wake_at: due }).execute();
      }
      if (action === 'rotate') {
        const key = issue();
        await update.set({ digest: key.digest }).execute();
        return { token: key.token };
      }
      if (action === 'revoke') await update.set({ digest: null }).execute();
      return { ok: true };
    });
  }
  async report(id: string, token: string | undefined, r: Receipt, now = Date.now()) {
    if (!token || !/^[\w-]{43}$/.test(token)) throw new UnauthorizedException('回执凭据无效');
    const verify = (digest: string | null) => {
      if (!digest || !timingSafeEqual(Buffer.from(digest), Buffer.from(hash(token))))
        throw new UnauthorizedException('回执凭据无效');
    };
    // Reject invalid tokens before taking a database write lock. Recheck under the lock for revocation.
    verify(
      (await visible(this.store.db).select('j.digest').where('j.id', '=', id).executeTakeFirst())
        ?.digest ?? null,
    );
    return this.store.db.transaction().execute(async (tx) => {
      const j = await locked(tx, id);
      verify(j.digest);
      if (r.runId) {
        const old = await tx
          .selectFrom('external_receipts')
          .select(['id', 'result', 'planned', 'due'])
          .where('job_id', '=', id)
          .where('run_key', '=', r.runId)
          .executeTakeFirst();
        if (old) {
          if (old.result !== r.result || old.planned !== (r.plannedAt ?? null))
            throw new ConflictException('同一运行标识已有不同回执');
          return { id: old.id, plannedAt: old.due };
        }
      }
      if (!j.enabled) throw new ConflictException('作业已暂停');
      const next = await advance(tx, j, now);
      let due: number | null = null;
      if (r.plannedAt !== undefined) {
        // A precise receipt may arrive while a restarted worker is still catching up.
        if (
          r.plannedAt === next ||
          (r.plannedAt > next &&
            r.plannedAt <= now &&
            r.plannedAt % 60000 === 0 &&
            times(j.cron, j.zone, r.plannedAt - 1)[0] === r.plannedAt)
        )
          await ensureCycle(tx, j, r.plannedAt);
        const c = await cycle(tx, id, r.plannedAt).executeTakeFirst();
        if (c && c.state !== 'PAUSED') due = c.due;
      } else if (next > now) {
        // Untagged late/ambiguous receipts cannot repair another period.
        const eligible = await tx
          .selectFrom('external_cycles')
          .select(['due', 'deadline', 'state'])
          .where('job_id', '=', id)
          .where('state', 'in', ['WAITING', 'MISSED', 'FAILED'])
          .orderBy('due', 'desc')
          .limit(2)
          .execute();
        if (
          eligible.length === 1 &&
          eligible[0].state === 'WAITING' &&
          eligible[0].due <= now &&
          now < eligible[0].deadline
        )
          due = eligible[0].due;
        if (
          !eligible.length &&
          !(await tx
            .selectFrom('external_cycles')
            .where('job_id', '=', id)
            .select('due')
            .executeTakeFirst())
        ) {
          await ensureCycle(tx, j, next);
          due = next;
        }
      }
      const rid = randomUUID();
      await tx
        .insertInto('external_receipts')
        .values({
          id: rid,
          job_id: id,
          run_key: r.runId ?? null,
          planned: r.plannedAt ?? null,
          due,
          result: r.result,
          summary: r.summary ?? '',
          received: now,
        })
        .execute();
      if (due !== null) await apply(tx, j, due, r, now);
      await tx
        .updateTable('external_jobs')
        .set({ last_received: now, ...(r.result === 'SUCCESS' ? { last_success: now } : {}) })
        .where('id', '=', id)
        .execute();
      return { id: rid, plannedAt: due };
    });
  }
  async assign(id: string, rid: string, due: number) {
    return this.store.db.transaction().execute(async (tx) => {
      const j = await locked(tx, id);
      const r = await tx
        .selectFrom('external_receipts')
        .selectAll()
        .where('job_id', '=', id)
        .where('id', '=', rid)
        .executeTakeFirst();
      if (!r) throw new NotFoundException('回执不存在');
      if (r.due === due) return { ok: true };
      if (r.due !== null || !j.enabled || (r.planned !== null && r.planned !== due))
        throw new ConflictException('此回执不能归入该周期');
      const c = await cycle(tx, id, due).executeTakeFirst();
      if (!c || c.state === 'PAUSED') throw new BadRequestException('请选择作业的有效周期');
      await tx.updateTable('external_receipts').set({ due }).where('id', '=', rid).execute();
      await apply(
        tx,
        j,
        due,
        { result: r.result === 'SUCCESS' ? 'SUCCESS' : 'FAILED' },
        Date.now(),
      );
      return { ok: true };
    });
  }
  async list(project: string, user: string) {
    return visible(this.store.db)
      .where('p.id', '=', project)
      .select([
        'j.id',
        'j.name',
        'j.service_id as serviceId',
        'j.cron',
        'j.zone',
        'j.grace',
        'j.enabled',
        'j.next_due as nextDue',
        'j.last_received as lastReceived',
        'j.last_success as lastSuccess',
      ])
      .select((eb) => [
        eb
          .exists(
            eb
              .selectFrom('external_subscriptions as b')
              .select('b.user_id')
              .whereRef('b.job_id', '=', 'j.id')
              .where('b.user_id', '=', user),
          )
          .as('subscribed'),
        eb('j.digest', 'is not', null).as('hasToken'),
        eb
          .selectFrom('external_cycles as c')
          .select('c.state')
          .whereRef('c.job_id', '=', 'j.id')
          .orderBy('c.due', 'desc')
          .limit(1)
          .as('status'),
        eb
          .selectFrom('external_cycles as c')
          .select('c.deadline')
          .whereRef('c.job_id', '=', 'j.id')
          .where('c.state', '=', 'WAITING')
          .orderBy('c.due')
          .limit(1)
          .as('pendingDeadline'),
      ])
      .orderBy('j.name')
      .orderBy('j.id')
      .execute();
  }
  async history(id: string) {
    const db = this.store.db;
    await job(db, id);
    const [cycles, receipts] = await Promise.all([
      db
        .selectFrom('external_cycles')
        .selectAll()
        .where('job_id', '=', id)
        .orderBy('due', 'desc')
        .limit(50)
        .execute(),
      db
        .selectFrom('external_receipts')
        .select(['id', 'run_key', 'planned', 'due', 'result', 'summary', 'received'])
        .where('job_id', '=', id)
        .orderBy('received', 'desc')
        .orderBy('id', 'desc')
        .limit(50)
        .execute(),
    ]);
    return { cycles, receipts };
  }
}
