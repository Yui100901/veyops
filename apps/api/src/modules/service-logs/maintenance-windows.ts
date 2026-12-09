import {
  BadRequestException,
  Body,
  ConflictException,
  Controller,
  Get,
  Injectable,
  Module,
  NotFoundException,
  Param,
  ParseUUIDPipe,
  Post,
  Req,
} from '@nestjs/common';
import { maintenanceImpact } from './maintenance-impact';
import {
  IsArray,
  ArrayMinSize,
  ArrayMaxSize,
  ArrayUnique,
  IsIn,
  IsInt,
  IsString,
  IsUUID,
  Length,
  Matches,
  Max,
  Min,
} from 'class-validator';
import { createHash, randomUUID } from 'node:crypto';
import type { Kysely } from 'kysely';
import { DatabaseService } from '../../core/database/database.service';
import type { Database } from '../../core/database/schema';
import { AuditService } from '../audit/audit.service';
import { Roles } from '../auth/auth.decorators';
import type { AuthRequest } from '../auth/auth.guard';
import { lockProjectGraph } from '../projects/project-guards';
import { monitorLocations } from './monitor-activity';

class WindowScope {
  @IsIn(['SERVER', 'GROUP']) scopeType!: 'SERVER' | 'GROUP';
  @IsUUID() scopeId!: string;
}
class ImpactScope {
  @IsArray()
  @ArrayMinSize(1)
  @ArrayMaxSize(250)
  @ArrayUnique()
  @IsUUID('all', { each: true })
  serverIds!: string[];
  @IsInt() @Min(0) @Max(8640000000000000) startsAt!: number;
  @IsInt() @Min(0) @Max(8640000000000000) endsAt!: number;
}
class CreateWindow extends WindowScope {
  @IsInt() @Min(0) @Max(8_640_000_000_000_000) startsAt!: number;
  @IsInt() @Min(0) @Max(8_640_000_000_000_000) endsAt!: number;
  @IsString() @Length(1, 300) reason!: string;
  @Matches(/^[a-f0-9]{64}$/) revision!: string;
}

export async function activeMaintenance(db: Kysely<Database>, serverId: string, now: number) {
  const row = await db
    .selectFrom('maintenance_window_servers as ws')
    .innerJoin('maintenance_windows as w', 'w.id', 'ws.window_id')
    .select('w.id')
    .where('ws.server_id', '=', serverId)
    .where('w.starts_at', '<=', now)
    .where('w.ends_at', '>', now)
    .where((eb) => eb.or([eb('w.ended_at', 'is', null), eb('w.ended_at', '>', now)]))
    .executeTakeFirst();
  return Boolean(row);
}

async function coverage(db: Kysely<Database>, { scopeType, scopeId }: WindowScope) {
  const scope =
    scopeType === 'GROUP'
      ? await db
          .selectFrom('server_groups')
          .select('name')
          .where('id', '=', scopeId)
          .executeTakeFirst()
      : await db
          .selectFrom('servers')
          .select('name')
          .where('id', '=', scopeId)
          .where('is_active', '=', 1)
          .executeTakeFirst();
  if (!scope) throw new NotFoundException('服务器或分组不存在或已停用');
  const hosts = db
    .selectFrom('servers')
    .select(['servers.id', 'servers.name'])
    .where('is_active', '=', 1);
  const servers = await (
    scopeType === 'SERVER'
      ? hosts.where('servers.id', '=', scopeId)
      : hosts
          .innerJoin('server_group_members as g', 'g.server_id', 'servers.id')
          .where('g.group_id', '=', scopeId)
  )
    .orderBy('servers.id')
    .execute();
  const locations = servers.length
    ? await monitorLocations(db)
        .select([
          'l.id',
          'l.server_id as serverId',
          'm.id as monitorId',
          'm.name as monitorName',
          'l.type',
        ])
        .where(
          'l.server_id',
          'in',
          servers.map((h) => h.id),
        )
        .where('l.removed_at', 'is', null)
        .where('l.monitor_enabled', '=', 1)
        .orderBy('l.id')
        .execute()
    : [];
  const result = { scopeType, scopeId, scopeName: scope.name, servers, locations };
  return { ...result, revision: createHash('sha256').update(JSON.stringify(result)).digest('hex') };
}

type Stored = Database['maintenance_windows'];
type Server = { id: string; name: string };

function present(row: Stored, servers: Server[], now: number) {
  const state =
    row.ended_at !== null || row.ends_at <= now
      ? 'ENDED'
      : row.starts_at <= now
        ? 'ACTIVE'
        : 'SCHEDULED';
  return {
    id: row.id,
    scopeType: row.scope_type,
    scopeId: row.scope_id,
    scopeName: row.scope_name,
    reason: row.reason,
    startsAt: row.starts_at,
    endsAt: row.ends_at,
    endedAt: row.ended_at,
    createdAt: row.created_at,
    state,
    servers,
  };
}

@Injectable()
export class MaintenanceWindows {
  constructor(
    private readonly database: DatabaseService,
    private readonly audit: AuditService,
  ) {}
  impact(input: ImpactScope) {
    return maintenanceImpact(this.database.db, input.serverIds, input);
  }
  preview(input: WindowScope) {
    return coverage(this.database.db, input);
  }
  async create(input: CreateWindow, userId: string) {
    const reason = input.reason.trim();
    if (!reason || input.endsAt <= input.startsAt || input.endsAt <= Date.now())
      throw new BadRequestException('请输入维护原因，结束时间必须晚于开始时间且在未来');
    return this.database.db.transaction().execute(async (tx) => {
      // Group edits take the same lock; the confirmed host snapshot is persisted atomically.
      await lockProjectGraph(tx);
      const scope = await coverage(tx, input);
      if (scope.revision !== input.revision)
        throw new ConflictException('覆盖范围已更改，请重新预览');
      if (!scope.servers.length) throw new BadRequestException('分组中没有启用的服务器');
      const now = Date.now();
      if (input.endsAt <= now) throw new BadRequestException('维护窗口已过期');
      const row: Stored = {
        id: randomUUID(),
        scope_type: input.scopeType,
        scope_id: input.scopeId,
        scope_name: scope.scopeName,
        reason,
        starts_at: input.startsAt,
        ends_at: input.endsAt,
        ended_at: null,
        created_at: now,
      };
      await tx.insertInto('maintenance_windows').values(row).execute();
      await tx
        .insertInto('maintenance_window_servers')
        .values(
          scope.servers.map((server) => ({
            window_id: row.id,
            server_id: server.id,
            server_name: server.name,
          })),
        )
        .execute();
      await this.audit.record(
        userId,
        'maintenance_window.create',
        'maintenance_window',
        row.id,
        {
          scopeType: input.scopeType,
          scopeId: input.scopeId,
          startsAt: input.startsAt,
          endsAt: input.endsAt,
          reason,
          serverCount: scope.servers.length,
        },
        tx,
      );
      return present(row, scope.servers, now);
    });
  }
  async end(id: string, userId: string) {
    return this.database.db.transaction().execute(async (tx) => {
      const now = Date.now();
      const closed = await tx
        .updateTable('maintenance_windows')
        .set({ ended_at: now })
        .where('id', '=', id)
        .where('ended_at', 'is', null)
        .where('ends_at', '>', now)
        .returningAll()
        .executeTakeFirst();
      if (closed)
        await this.audit.record(userId, 'maintenance_window.end', 'maintenance_window', id, {}, tx);
      const row =
        closed ??
        (await tx
          .selectFrom('maintenance_windows')
          .selectAll()
          .where('id', '=', id)
          .executeTakeFirst());
      if (!row) throw new NotFoundException('维护窗口不存在');
      const servers = await tx
        .selectFrom('maintenance_window_servers')
        .select(['server_id as id', 'server_name as name'])
        .where('window_id', '=', id)
        .orderBy('server_id')
        .execute();
      return present(row, servers, now);
    });
  }
  async list() {
    const db = this.database.db;
    const now = Date.now();
    const ended = db
      .selectFrom('maintenance_windows')
      .select('id')
      .where((eb) => eb.or([eb('ended_at', 'is not', null), eb('ends_at', '<=', now)]))
      .orderBy((eb) => eb.fn.coalesce('ended_at', 'ends_at'), 'desc')
      .orderBy('id')
      .limit(100);
    const rows = await db
      .selectFrom('maintenance_windows')
      .selectAll()
      .where((eb) =>
        eb.or([
          eb.and([eb('ended_at', 'is', null), eb('ends_at', '>', now)]),
          eb('id', 'in', ended),
        ]),
      )
      .orderBy((eb) =>
        eb
          .case()
          .when(eb.and([eb('ended_at', 'is', null), eb('ends_at', '>', now)]))
          .then(0)
          .else(1)
          .end(),
      )
      .orderBy((eb) =>
        eb
          .case()
          .when(eb.and([eb('ended_at', 'is', null), eb('ends_at', '>', now)]))
          .then(eb.ref('starts_at'))
          .else(null)
          .end(),
      )
      .orderBy((eb) => eb.fn.coalesce('ended_at', 'ends_at'), 'desc')
      .orderBy('id')
      .execute();
    const members = new Map<string, Server[]>();
    for (let i = 0; i < rows.length; i += 300) {
      const hosts = await db
        .selectFrom('maintenance_window_servers')
        .select(['window_id', 'server_id as id', 'server_name as name'])
        .where(
          'window_id',
          'in',
          rows.slice(i, i + 300).map((r) => r.id),
        )
        .orderBy('server_id')
        .execute();
      for (const { window_id, ...server } of hosts) {
        const group = members.get(window_id);
        if (group) group.push(server);
        else members.set(window_id, [server]);
      }
    }
    return rows.map((row) => present(row, members.get(row.id) ?? [], now));
  }
}

@Controller('maintenance-windows')
@Roles('ADMIN', 'OPERATOR')
class MaintenanceWindowController {
  constructor(private readonly windows: MaintenanceWindows) {}
  @Post('impact') impact(@Body() input: ImpactScope) {
    return this.windows.impact(input);
  }
  @Get() list() {
    return this.windows.list();
  }
  @Post('preview') preview(@Body() scope: WindowScope) {
    return this.windows.preview(scope);
  }
  @Post() create(@Body() input: CreateWindow, @Req() req: AuthRequest) {
    return this.windows.create(input, req.user.id);
  }
  @Post(':id/end') end(@Param('id', ParseUUIDPipe) id: string, @Req() req: AuthRequest) {
    return this.windows.end(id, req.user.id);
  }
}

@Module({ controllers: [MaintenanceWindowController], providers: [MaintenanceWindows] })
export class MaintenanceWindowsModule {}
