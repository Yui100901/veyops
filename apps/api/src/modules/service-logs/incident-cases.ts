import {
  BadRequestException,
  Body,
  ConflictException,
  Controller,
  ForbiddenException,
  Get,
  Injectable,
  NotFoundException,
  Param,
  ParseUUIDPipe,
  Post,
  Req,
} from '@nestjs/common';
import { IsIn, IsInt, IsOptional, IsString, IsUUID, MaxLength, Min } from 'class-validator';
import { randomUUID } from 'node:crypto';
import type { Kysely } from 'kysely';
import { DatabaseService } from '../../core/database/database.service';
import type { Database } from '../../core/database/schema';
import { Roles, type CurrentUser } from '../auth/auth.decorators';
import type { AuthRequest } from '../auth/auth.guard';
import { monitorEventQuery } from './monitor-activity';

class Change {
  @IsIn(['CLAIM', 'TRANSFER', 'NOTE', 'REVIEW']) action!: 'CLAIM' | 'TRANSFER' | 'NOTE' | 'REVIEW';
  @IsInt() @Min(0) revision!: number;
  @IsOptional() @IsUUID() owner?: string;
  @IsOptional() @IsString() @MaxLength(500) note?: string;
  @IsOptional() @IsUUID() taskId?: string;
}
const states = (owner: string | null, recovered: number | null, reviewed: number | null) =>
  reviewed ? '已复核' : recovered ? '已恢复、待复核' : owner ? '处理中' : '待认领';
async function episode(db: Kysely<Database>, id: string) {
  const event = await monitorEventQuery(db)
    .select([
      'e.id',
      'e.kind',
      'e.status',
      'e.created_at',
      'e.host_event_id',
      'l.id as location',
      'l.server_id',
      'm.id as monitor',
      'm.project_id',
    ])
    .where('e.id', '=', id)
    .executeTakeFirst();
  if (!event) throw new NotFoundException('告警不存在或已归档');
  let anchor = id,
    recovered: number | null = null;
  if (event.host_event_id) {
    anchor = event.host_event_id;
    const members = db.selectFrom('service_monitor_events').where('host_event_id', '=', anchor);
    const active = await db
      .selectFrom('service_monitor_host_outages')
      .select('event_id')
      .where('event_id', '=', anchor)
      .executeTakeFirst();
    if (!active)
      recovered =
        (await members.select((eb) => eb.fn.max('host_recovered_at').as('at')).executeTakeFirst())
          ?.at ?? null;
  } else {
    const history = db
      .selectFrom('service_monitor_events')
      .where('location_id', '=', event.location);
    if (event.kind === 'RUNNING') return null;
    if (event.status === 'RUNNING' && event.kind !== 'RECOVERED') {
      recovered = event.created_at;
    } else {
      const boundary = await history
        .select('created_at')
        .where('created_at', '<', event.created_at)
        .where((eb) => eb.or([eb('status', '=', 'RUNNING'), eb('host_event_id', 'is not', null)]))
        .orderBy('created_at', 'desc')
        .executeTakeFirst();
      const first = await history
        .select(['id', 'created_at'])
        .where('host_event_id', 'is', null)
        .where('status', '!=', 'RUNNING')
        .where('created_at', '>', boundary?.created_at ?? -1)
        .where('created_at', '<=', event.created_at)
        .orderBy('created_at')
        .orderBy('id')
        .executeTakeFirst();
      if (first) anchor = first.id;
      const end = await history
        .select('created_at')
        .where('created_at', '>=', first?.created_at ?? event.created_at)
        .where('status', '=', 'RUNNING')
        .orderBy('created_at')
        .executeTakeFirst();
      recovered = end?.created_at ?? null;
    }
  }
  return { event, anchor, recovered };
}
function eventHref(monitor: string, location: string, id: string) {
  return (
    '#/service-management/' +
    monitor +
    '?' +
    new URLSearchParams({ locationId: location, eventId: id })
  );
}

@Injectable()
export class IncidentCases {
  constructor(private readonly store: DatabaseService) {}
  async detail(id: string, user: CurrentUser) {
    const db = this.store.db,
      scope = await episode(db, id);
    if (!scope) return null;
    const row = await db
      .selectFrom('incident_cases as c')
      .leftJoin('users as u', 'u.id', 'c.owner_id')
      .select(['c.id', 'c.owner_id', 'u.username', 'c.revision', 'c.reviewed_at'])
      .where('c.anchor_id', '=', scope.anchor)
      .executeTakeFirst();
    const history = row
      ? await db
          .selectFrom('incident_history')
          .select([
            'revision',
            'action',
            'actor',
            'previous_owner',
            'next_owner',
            'note',
            'task_id',
            'at',
          ])
          .where('case_id', '=', row.id)
          .orderBy('revision', 'desc')
          .execute()
      : [];
    const canManage = user.role === 'ADMIN' || row?.owner_id === user.id;
    return {
      revision: row?.revision ?? 0,
      owner: row?.username ?? null,
      state: states(row?.owner_id ?? null, scope.recovered, row?.reviewed_at ?? null),
      recoveredAt: scope.recovered,
      reviewedAt: row?.reviewed_at ?? null,
      canManage,
      history,
    };
  }
  async change(id: string, input: Change, user: CurrentUser) {
    const db = this.store.db,
      note = input.note?.trim() ?? '';
    await db.transaction().execute(async (tx) => {
      // Make SQLite acquire its write lock before reading the revision.
      if (this.store.client === 'sqlite')
        await tx
          .updateTable('service_monitor_events')
          .set((eb) => ({ message: eb.ref('message') }))
          .where('id', '=', id)
          .execute();
      const scope = await episode(tx, id);
      if (!scope) throw new BadRequestException('该事件无需认领');
      await tx
        .insertInto('incident_cases')
        .values({
          id: randomUUID(),
          anchor_id: scope.anchor,
          owner_id: null,
          revision: 0,
          reviewed_at: null,
          latest_note: '',
          latest_task: null,
        })
        .onConflict((c) => c.column('anchor_id').doNothing())
        .execute();
      const row = await tx
        .selectFrom('incident_cases')
        .selectAll()
        .where('anchor_id', '=', scope.anchor)
        .$if(this.store.client === 'postgres', (q) => q.forUpdate())
        .executeTakeFirstOrThrow();
      const oldOwner = row.owner_id
        ? (
            await tx
              .selectFrom('users')
              .select('username')
              .where('id', '=', row.owner_id)
              .executeTakeFirst()
          )?.username
        : null;
      if (input.revision !== row.revision || row.reviewed_at !== null)
        throw new ConflictException(
          '记录已更新，当前负责人为 ' + (oldOwner ?? '待认领') + '，请刷新',
        );
      let owner = row.owner_id,
        ownerName = oldOwner;
      const now = Date.now();
      if (input.action === 'CLAIM') {
        if (owner) throw new ConflictException('已由 ' + oldOwner + ' 认领');
        owner = user.id;
        ownerName = user.username;
      } else {
        if (user.role !== 'ADMIN' && owner !== user.id)
          throw new ForbiddenException('仅负责人或管理员可修改');
        if (input.action === 'TRANSFER') {
          if (!note || !input.owner || input.owner === owner)
            throw new BadRequestException('请选择新的负责人并填写交接说明');
          const member = await tx
            .selectFrom('users')
            .select(['id', 'username'])
            .where('id', '=', input.owner)
            .where('status', '=', 'ACTIVE')
            .where('role', 'in', ['ADMIN', 'OPERATOR'])
            .executeTakeFirst();
          if (!member) throw new BadRequestException('接手人不可用');
          owner = member.id;
          ownerName = member.username;
        }
        if (input.action === 'REVIEW' && scope.recovered === null)
          throw new ConflictException('监控尚未观测到恢复');
        if (input.action === 'NOTE' && !note && !input.taskId)
          throw new BadRequestException('请输入备注或关联任务');
      }
      if (input.taskId) {
        const task = await tx
          .selectFrom('tasks as t')
          .leftJoin('projects as p', 'p.id', 't.project_id')
          .select('t.id')
          .where('t.id', '=', input.taskId)
          .where('p.deleted_at', 'is', null)
          .where('t.deleted_at', 'is', null)
          .executeTakeFirst();
        if (!task) throw new NotFoundException('任务不可用');
      }
      const revision = row.revision + 1;
      await tx
        .updateTable('incident_cases')
        .set({
          owner_id: owner,
          revision,
          reviewed_at: input.action === 'REVIEW' ? now : null,
          latest_note: note || row.latest_note,
          latest_task: input.taskId ?? row.latest_task,
        })
        .where('id', '=', row.id)
        .execute();
      await tx
        .insertInto('incident_history')
        .values({
          id: randomUUID(),
          case_id: row.id,
          revision,
          action: input.action,
          actor: user.username,
          previous_owner: oldOwner ?? null,
          next_owner: ownerName ?? null,
          note,
          task_id: input.taskId ?? null,
          at: now,
        })
        .execute();
      if (input.action === 'TRANSFER') {
        const root = await monitorEventQuery(tx)
          .select(['m.id as monitor', 'l.id as location', 'm.project_id'])
          .where('e.id', '=', scope.anchor)
          .executeTakeFirst();
        const link = root ?? scope.event;
        await tx
          .insertInto('operations_notices')
          .values({
            id: randomUUID(),
            user_id: owner!,
            event_key: row.id + '/' + revision,
            project_id: link.project_id,
            title: '告警已转交给你',
            message: user.username + '：' + note,
            href: eventHref(link.monitor, link.location, root ? scope.anchor : id),
            level: 'WARNING',
            created_at: now,
            read_at: null,
          })
          .execute();
      }
    });
    return this.detail(id, user);
  }
  async linked(task: string) {
    return monitorEventQuery(this.store.db)
      .innerJoin('incident_cases as c', 'c.anchor_id', 'e.id')
      .innerJoin('incident_history as ih', 'ih.case_id', 'c.id')
      .select(['e.id', 'm.id as monitorId', 'l.id as locationId'])
      .distinct()
      .where('ih.task_id', '=', task)
      .execute();
  }
  members() {
    return this.store.db
      .selectFrom('users')
      .select(['id', 'username'])
      .where('status', '=', 'ACTIVE')
      .where('role', 'in', ['ADMIN', 'OPERATOR'])
      .orderBy('username')
      .execute();
  }
}
@Controller()
export class IncidentController {
  constructor(private readonly cases: IncidentCases) {}
  @Get('service-monitor-events/:id/collaboration') detail(
    @Param('id', ParseUUIDPipe) id: string,
    @Req() req: AuthRequest,
  ) {
    return this.cases.detail(id, req.user);
  }
  @Post('service-monitor-events/:id/collaboration') @Roles('ADMIN', 'OPERATOR') change(
    @Param('id', ParseUUIDPipe) id: string,
    @Body() input: Change,
    @Req() req: AuthRequest,
  ) {
    return this.cases.change(id, input, req.user);
  }
  @Get('incident-members') @Roles('ADMIN', 'OPERATOR') members() {
    return this.cases.members();
  }
  @Get('tasks/:id/incidents') linked(@Param('id', ParseUUIDPipe) id: string) {
    return this.cases.linked(id);
  }
}
