import {
  BadRequestException,
  Controller,
  Get,
  Global,
  Injectable,
  Module,
  Query,
} from '@nestjs/common';
import { Type } from 'class-transformer';
import { IsIn, IsInt, IsOptional, IsString, Max, MaxLength, Min } from 'class-validator';
import { randomUUID } from 'node:crypto';
import { sql, type Expression, type Transaction } from 'kysely';
import { DatabaseService } from '../../core/database/database.service';
import type { Database } from '../../core/database/schema';

class AuditQuery {
  @IsOptional() @IsString() @MaxLength(160) action?: string;
  @IsOptional() @IsString() @MaxLength(160) resourceType?: string;
  @IsOptional() @IsString() @MaxLength(160) resourceId?: string;
  @IsOptional() @IsString() @MaxLength(160) actor?: string;
  @IsOptional() @IsIn(['USER', 'SYSTEM']) actorType?: 'USER' | 'SYSTEM';
  @IsOptional() @Type(() => Number) @IsInt() @Min(0) @Max(Number.MAX_SAFE_INTEGER) from?: number;
  @IsOptional() @Type(() => Number) @IsInt() @Min(0) @Max(Number.MAX_SAFE_INTEGER) to?: number;
  @IsOptional() @Type(() => Number) @IsInt() @Min(1) @Max(200) limit?: number;
  @IsOptional() @IsString() @MaxLength(160) cursor?: string;
}

function contains(column: Expression<unknown>, value: string) {
  const pattern = '%' + value.trim().replace(/[!%_]/g, '!$&') + '%';
  return sql<boolean>`lower(${column}) like lower(${pattern}) escape '!'`;
}

const sensitiveAuditKeys = new Set([
  'password',
  'currentpassword',
  'oldpassword',
  'newpassword',
  'passwordhash',
  'token',
  'accesstoken',
  'refreshtoken',
  'apikey',
  'apisecret',
  'secret',
  'privatekey',
  'passphrase',
  'authorization',
  'cookie',
  'ciphertext',
  'authtag',
  'nonce',
  'credentialnonce',
  'plaintext',
]);

function auditDetail(value: unknown): unknown {
  if (Array.isArray(value)) return value.map(auditDetail);
  if (!value || typeof value !== 'object') return value;
  return Object.fromEntries(
    Object.entries(value).map(([key, item]) => [
      key,
      sensitiveAuditKeys.has(key.replace(/[_-]/g, '').toLowerCase())
        ? '[REDACTED]'
        : auditDetail(item),
    ]),
  );
}

@Injectable()
export class AuditService {
  constructor(private readonly database: DatabaseService) {}
  async record(
    userId: string | null,
    action: string,
    resourceType: string,
    resourceId: string | null,
    detail: Record<string, unknown> = {},
    transaction?: Transaction<Database>,
  ) {
    await (transaction ?? this.database.db)
      .insertInto('audit_logs')
      .values({
        id: randomUUID(),
        actor_type: userId ? 'USER' : 'SYSTEM',
        user_id: userId,
        action,
        resource_type: resourceType,
        resource_id: resourceId,
        request_id: null,
        details_json: JSON.stringify(auditDetail(detail)),
        created_at: Date.now(),
      })
      .execute();
  }
  async records(filters: AuditQuery) {
    if (filters.from !== undefined && filters.to !== undefined && filters.from >= filters.to)
      throw new BadRequestException('结束时间必须晚于开始时间');
    let query = this.database.db
      .selectFrom('audit_logs as log')
      .leftJoin('users as actor', 'actor.id', 'log.user_id')
      .select([
        'log.id',
        'log.action',
        'log.resource_type as resourceType',
        'log.resource_id as resourceId',
        'log.actor_type as actorType',
        'log.user_id as actorId',
        'actor.username as actorName',
        'log.created_at as createdAt',
      ]);
    const { action, resourceType, resourceId, actor, actorType, from, to } = filters;
    if (action?.trim()) query = query.where(({ ref }) => contains(ref('log.action'), action));
    if (resourceType?.trim())
      query = query.where(({ ref }) => contains(ref('log.resource_type'), resourceType));
    if (resourceId?.trim())
      query = query.where(({ ref }) => contains(ref('log.resource_id'), resourceId));
    if (actor?.trim())
      query = query.where(({ ref, or }) =>
        or([contains(ref('log.user_id'), actor), contains(ref('actor.username'), actor)]),
      );
    if (actorType) query = query.where('log.actor_type', '=', actorType);
    if (from !== undefined) query = query.where('log.created_at', '>=', from);
    if (to !== undefined) query = query.where('log.created_at', '<', to);
    if (filters.cursor !== undefined) {
      const cursor = /^(\d{1,16})\.([a-zA-Z0-9_-]{1,128})$/.exec(filters.cursor);
      if (!cursor || !Number.isSafeInteger(Number(cursor[1])))
        throw new BadRequestException('审计记录翻页位置无效');
      query = query.where(
        sql<boolean>`(log.created_at, log.id) < (${Number(cursor[1])}, ${cursor[2]})`,
      );
    }
    const limit = filters.limit ?? 50;
    const rows = await query
      .orderBy('log.created_at', 'desc')
      .orderBy('log.id', 'desc')
      .limit(limit + 1)
      .execute();
    const items = rows.slice(0, limit);
    const last = items.at(-1);
    return {
      items,
      nextCursor: rows.length > limit && last ? last.createdAt + '.' + last.id : null,
    };
  }
  async list() {
    const rows = await this.database.db
      .selectFrom('audit_logs')
      .selectAll()
      .orderBy('created_at', 'desc')
      .limit(200)
      .execute();
    return rows.map((r) => ({
      id: r.id,
      actorId: r.user_id,
      actorType: r.actor_type,
      action: r.action,
      resourceType: r.resource_type,
      resourceId: r.resource_id,
      detail: auditDetail(JSON.parse(r.details_json)),
      createdAt: r.created_at,
    }));
  }
}
@Controller('audit')
class AuditController {
  constructor(private readonly audit: AuditService) {}
  @Get() list() {
    return this.audit.list();
  }
  @Get('records') records(@Query() query: AuditQuery) {
    return this.audit.records(query);
  }
}
@Global()
@Module({ controllers: [AuditController], providers: [AuditService], exports: [AuditService] })
export class AuditModule {}
