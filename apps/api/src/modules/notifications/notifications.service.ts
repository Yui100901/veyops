import {
  BadRequestException,
  HttpException,
  HttpStatus,
  Injectable,
  NotFoundException,
  OnApplicationBootstrap,
} from '@nestjs/common';
import { createHmac, randomInt, timingSafeEqual } from 'node:crypto';
import type { Transaction } from 'kysely';
import { encryptionKey } from '../../core/config';
import { DatabaseService } from '../../core/database/database.service';
import type { Database } from '../../core/database/schema';
import { NotificationMailService } from './notification-mail.service';
import { recordTaskNotices } from './task-notice-ledger';
import { operationsInbox, operationsNotices } from './operations-notices';
import { addressProbeInbox, addressProbeNotices } from './address-probe-alerts';
import { capacityInbox, capacityNotices } from '../monitoring/mount-capacity';
import { monitorInbox, monitorNotices } from '../service-logs/monitor-activity';
import type {
  NotificationPreferencesDto,
  NotificationSubscriptionDto,
  NotificationSummary,
  NotificationsQuery,
} from './notification.types';

const verificationTtl = 10 * 60 * 1000;
const verificationInterval = 60 * 1000;
const maxVerificationAttempts = 5;

@Injectable()
export class NotificationsService implements OnApplicationBootstrap {
  constructor(
    private readonly database: DatabaseService,
    private readonly mail: NotificationMailService,
  ) {}

  onApplicationBootstrap() {
    if (process.env.WORKER_ENABLED !== 'false') this.start();
  }

  start() {
    this.mail.start();
  }

  recordTaskCompletion(tx: Transaction<Database>, taskId: string, now: number) {
    return recordTaskNotices(tx, this.database.client, taskId, now);
  }

  private inbox(userId: string) {
    return this.database.db
      .selectFrom('user_notifications as n')
      .innerJoin('notification_events as e', 'e.id', 'n.event_id')
      .innerJoin('projects as p', 'p.id', 'e.project_id')
      .where('n.user_id', '=', userId)
      .where('p.deleted_at', 'is', null);
  }

  async unreadCount(userId: string) {
    const { count } = await this.inbox(userId)
      .select((eb) => eb.fn.countAll<number | string>().as('count'))
      .where('n.read_at', 'is', null)
      .executeTakeFirstOrThrow();
    const monitor = await monitorInbox(this.database.db, userId)
      .select((eb) => eb.fn.countAll().as('count'))
      .where('n.read_at', 'is', null)
      .executeTakeFirstOrThrow();
    const address = await addressProbeInbox(this.database.db, userId)
      .select((eb) => eb.fn.countAll().as('count'))
      .where('n.read_at', 'is', null)
      .executeTakeFirstOrThrow();
    const capacity = await capacityInbox(this.database.db, userId)
      .select((eb) => eb.fn.countAll().as('count'))
      .where('n.read_at', 'is', null)
      .executeTakeFirstOrThrow();
    const ops = await operationsInbox(this.database.db, userId)
      .where('n.read_at', 'is', null)
      .select((eb) => eb.fn.countAll().as('count'))
      .executeTakeFirstOrThrow();
    return {
      unreadCount:
        Number(ops.count) +
        Number(count) +
        Number(monitor.count) +
        Number(address.count) +
        Number(capacity.count),
    };
  }

  async list(userId: string, filters: NotificationsQuery) {
    const { unreadCount } = await this.unreadCount(userId);
    let query = this.inbox(userId)
      .leftJoin('services as s', 's.id', 'e.service_id')
      .leftJoin('environments as env', 'env.id', 'e.environment_id')
      .leftJoin('notification_mail as mail', 'mail.notification_id', 'n.id')
      .select([
        'n.id',
        'n.read_at as readAt',
        'n.created_at as createdAt',
        'e.task_id as taskId',
        'e.project_id as projectId',
        'p.name as projectName',
        'e.service_id as serviceId',
        's.name as serviceName',
        'e.environment_id as environmentId',
        'env.name as environmentName',
        'e.status',
        'e.stage',
        'e.level',
        'e.summary_json',
        'mail.status as mailStatus',
        'mail.attempts as mailAttempts',
        'mail.error as mailReason',
        'mail.available_at as mailAvailableAt',
      ]);
    if (filters.projectId) query = query.where('e.project_id', '=', filters.projectId);
    if (filters.level) query = query.where('e.level', '=', filters.level);
    if (filters.unread !== undefined)
      query = query.where('n.read_at', filters.unread === 'true' ? 'is' : 'is not', null);
    const rows = await query
      .orderBy('n.created_at', 'desc')
      .orderBy('n.id', 'desc')
      .limit(200)
      .execute();
    const taskItems = rows.map(({ summary_json, mailAttempts, mailReason, mailAvailableAt, ...row }) => ({
      ...row,
      ...(row.mailStatus && {
        mailAttempts, mailReason, mailNextAt: row.mailStatus === 'PENDING' ? mailAvailableAt : null,
      }),
      summary: JSON.parse(summary_json) as NotificationSummary,
    }));
    const [monitorItems, addressItems, capacityItems, operations] = await Promise.all([
      monitorNotices(this.database.db, userId, filters),
      addressProbeNotices(this.database.db, userId, filters),
      capacityNotices(this.database.db, userId, filters),
      operationsNotices(this.database.db, userId, filters),
    ]);
    const items = [...taskItems, ...monitorItems, ...addressItems, ...capacityItems, ...operations]
      .sort((a, b) => Number(b.createdAt) - Number(a.createdAt) || b.id.localeCompare(a.id))
      .slice(0, 200);
    return { unreadCount, items };
  }

  async markRead(userId: string, id?: string) {
    const operations = operationsInbox(this.database.db, userId).select('n.id');
    const visible = this.inbox(userId).select('n.id');
    const monitor = monitorInbox(this.database.db, userId).select('n.id');
    const address = addressProbeInbox(this.database.db, userId).select('n.id');
    const capacity = capacityInbox(this.database.db, userId).select('n.id');
    if (
      id &&
      !(await visible.where('n.id', '=', id).executeTakeFirst()) &&
      !(await monitor.where('n.id', '=', id).executeTakeFirst()) &&
      !(await address.where('n.id', '=', id).executeTakeFirst()) &&
      !(await operations.where('n.id', '=', id).executeTakeFirst()) &&
      !(await capacity.where('n.id', '=', id).executeTakeFirst())
    )
      throw new NotFoundException('通知不存在');
    let update = this.database.db
      .updateTable('user_notifications')
      .set({ read_at: Date.now() })
      .where('read_at', 'is', null)
      .where('id', 'in', visible);
    if (id) update = update.where('id', '=', id);
    let monitorUpdate = this.database.db
      .updateTable('service_monitor_notices')
      .set({ read_at: Date.now() })
      .where('read_at', 'is', null)
      .where('id', 'in', monitor);
    if (id) monitorUpdate = monitorUpdate.where('id', '=', id);
    let addressUpdate = this.database.db
      .updateTable('address_probe_alert_receipts')
      .set({ read_at: Date.now() })
      .where('read_at', 'is', null)
      .where('id', 'in', address);
    if (id) addressUpdate = addressUpdate.where('id', '=', id);
    await this.database.db.transaction().execute(async (tx) => {
      await tx
        .updateTable('operations_notices')
        .set({ read_at: Date.now() })
        .where('read_at', 'is', null)
        .where('id', 'in', operations)
        .$if(!!id, (q) => q.where('id', '=', id!))
        .execute();
      await tx.executeQuery(addressUpdate.compile());
      await tx.executeQuery(update.compile());
      await tx.executeQuery(monitorUpdate.compile());
      await tx
        .updateTable('mount_capacity_notices')
        .set({ read_at: Date.now() })
        .where('read_at', 'is', null)
        .where('id', 'in', capacity)
        .$if(!!id, (q) => q.where('id', '=', id!))
        .execute();
    });
    return { success: true };
  }

  private async lockPreferences(tx: Transaction<Database>, userId: string) {
    await tx
      .insertInto('notification_preferences')
      .values({ user_id: userId })
      .onConflict((conflict) => conflict.column('user_id').doNothing())
      .execute();
    return tx
      .updateTable('notification_preferences')
      .set((eb) => ({ user_id: eb.ref('user_id') }))
      .where('user_id', '=', userId)
      .returningAll()
      .executeTakeFirstOrThrow();
  }

  async preferences(userId: string) {
    const row = await this.database.db
      .selectFrom('notification_preferences')
      .select(['email', 'email_enabled', 'minimum_level', 'verified_at'])
      .where('user_id', '=', userId)
      .executeTakeFirst();
    return {
      email: row?.email ?? null,
      emailEnabled: row?.email_enabled === 1,
      minimumLevel: row?.minimum_level ?? 'FAILURE',
      verifiedAt: row?.verified_at ?? null,
    };
  }

  async savePreferences(userId: string, input: NotificationPreferencesDto) {
    const email = input.email?.trim().toLowerCase() ?? null;
    await this.database.db.transaction().execute(async (tx) => {
      const current = await this.lockPreferences(tx, userId);
      if (input.emailEnabled && !email)
        throw new BadRequestException('启用邮件通知须先设置收件邮箱');
      const changed = email !== current.email;
      await tx
        .updateTable('notification_preferences')
        .set({
          email,
          email_enabled: input.emailEnabled ? 1 : 0,
          minimum_level: input.minimumLevel,
          ...(changed && {
            verified_at: null,
            verification_hash: null,
            verification_expires_at: null,
            verification_attempts: 0,
          }),
        })
        .where('user_id', '=', userId)
        .execute();
    });
    return this.preferences(userId);
  }

  async subscriptions(userId: string) {
    const subscriptions = await this.database.db
      .selectFrom('notification_subscriptions as s')
      .innerJoin('projects as p', 'p.id', 's.project_id')
      .select(['s.project_id as projectId', 's.stage'])
      .where('s.user_id', '=', userId)
      .where('p.deleted_at', 'is', null)
      .orderBy('s.project_id')
      .orderBy('s.stage')
      .execute();
    return { subscriptions };
  }

  async saveSubscriptions(userId: string, subscriptions: NotificationSubscriptionDto[]) {
    const unique = [
      ...new Map(subscriptions.map((item) => [`${item.projectId}:${item.stage}`, item])).values(),
    ];
    await this.database.db.transaction().execute(async (tx) => {
      await this.lockPreferences(tx, userId);
      if (unique.length) {
        const ids = [...new Set(unique.map((item) => item.projectId))];
        const projects = await tx
          .selectFrom('projects')
          .select('id')
          .where('id', 'in', ids)
          .where('deleted_at', 'is', null)
          .execute();
        if (projects.length !== ids.length) throw new BadRequestException('订阅含不可访问项目');
      }
      await tx.deleteFrom('notification_subscriptions').where('user_id', '=', userId).execute();
      for (let offset = 0; offset < unique.length; offset += 100) {
        await tx
          .insertInto('notification_subscriptions')
          .values(
            unique
              .slice(offset, offset + 100)
              .map((item) => ({ user_id: userId, project_id: item.projectId, stage: item.stage })),
          )
          .execute();
      }
    });
    return this.subscriptions(userId);
  }

  private verificationHash(userId: string, email: string, code: string) {
    return createHmac('sha256', encryptionKey())
      .update(JSON.stringify(['notification-email-v1', userId, email, code]))
      .digest('hex');
  }

  async requestVerification(userId: string) {
    const code = String(randomInt(0, 1_000_000)).padStart(6, '0');
    const now = Date.now();
    const { email, hash } = await this.database.db.transaction().execute(async (tx) => {
      const current = await this.lockPreferences(tx, userId);
      if (!current.email) throw new BadRequestException('请先设置收件邮箱');
      if (current.verified_at !== null) throw new BadRequestException('该邮箱已验证');
      if (
        current.verification_requested_at !== null &&
        current.verification_requested_at > now - verificationInterval
      )
        throw new HttpException('请稍后再次发送验证码', HttpStatus.TOO_MANY_REQUESTS);
      const hash = this.verificationHash(userId, current.email, code);
      await tx
        .updateTable('notification_preferences')
        .set({
          verification_hash: hash,
          verification_requested_at: now,
          verification_expires_at: now + verificationTtl,
          verification_attempts: 0,
        })
        .where('user_id', '=', userId)
        .execute();
      return { email: current.email, hash };
    });
    try {
      await this.mail.sendVerification(email, code);
    } catch (error) {
      await this.database.db
        .updateTable('notification_preferences')
        .set({ verification_hash: null, verification_expires_at: null })
        .where('user_id', '=', userId)
        .where('verification_hash', '=', hash)
        .execute();
      throw error;
    }
    return { success: true };
  }

  async confirmVerification(userId: string, code: string) {
    const verified = await this.database.db.transaction().execute(async (tx) => {
      const current = await this.lockPreferences(tx, userId);
      const now = Date.now();
      if (
        !current.email ||
        !current.verification_hash ||
        current.verification_expires_at === null ||
        current.verification_expires_at <= now ||
        current.verification_attempts >= maxVerificationAttempts
      )
        return false;
      const expected = Buffer.from(current.verification_hash, 'hex');
      const actual = Buffer.from(this.verificationHash(userId, current.email, code), 'hex');
      const match = expected.length === actual.length && timingSafeEqual(expected, actual);
      await tx
        .updateTable('notification_preferences')
        .set(
          match
            ? {
                verified_at: now,
                verification_hash: null,
                verification_expires_at: null,
                verification_attempts: 0,
              }
            : { verification_attempts: current.verification_attempts + 1 },
        )
        .where('user_id', '=', userId)
        .execute();
      return match;
    });
    if (!verified) throw new BadRequestException('验证码无效或已过期');
    return this.preferences(userId);
  }
}
