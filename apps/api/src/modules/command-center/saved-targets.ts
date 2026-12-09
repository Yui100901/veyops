import {
  BadRequestException,
  Body,
  ConflictException,
  Controller,
  Delete,
  ForbiddenException,
  Get,
  NotFoundException,
  Param,
  ParseUUIDPipe,
  Patch,
  Post,
  Req,
} from '@nestjs/common';
import {
  ArrayMaxSize,
  IsArray,
  IsInt,
  IsOptional,
  IsString,
  IsUUID,
  Length,
  MaxLength,
  Min,
} from 'class-validator';
import { randomUUID } from 'node:crypto';
import type { Kysely } from 'kysely';
import { DatabaseService } from '../../core/database/database.service';
import type { Database } from '../../core/database/schema';
import type { SavedTargetsTable } from '../../core/database/saved-target-migration';
import { AuditService } from '../audit/audit.service';
import { Roles, type CurrentUser } from '../auth/auth.decorators';
import type { AuthRequest } from '../auth/auth.guard';
import { lockProjectGraph } from '../projects/project-guards';

class TargetRule {
  @IsString() @Length(1, 120) name!: string;
  @IsOptional()
  @IsArray()
  @ArrayMaxSize(30)
  @IsString({ each: true })
  @MaxLength(100, { each: true })
  tags?: string[];
  @IsOptional()
  @IsArray()
  @ArrayMaxSize(100)
  @IsUUID(undefined, { each: true })
  includeServerIds?: string[];
  @IsOptional()
  @IsArray()
  @ArrayMaxSize(100)
  @IsUUID(undefined, { each: true })
  excludeServerIds?: string[];
}
class UpdateTargetRule extends TargetRule {
  @IsInt() @Min(1) expectedRevision!: number;
}

export interface SavedMember {
  id: string;
  name: string;
  host: string;
}

export function savedTargetChanges(previous: SavedMember[] | null, current: SavedMember[]) {
  if (previous === null) return { added: [], removed: [] };
  const previousIds = new Set(previous.map((s) => s.id));
  const currentIds = new Set(current.map((s) => s.id));
  return {
    added: current.filter((s) => !previousIds.has(s.id)),
    removed: previous.filter((s) => !currentIds.has(s.id)),
  };
}

function ruleView(row: Omit<SavedTargetsTable, 'confirmed_json'>) {
  return {
    id: row.id,
    name: row.name,
    tags: JSON.parse(row.tags_json) as string[],
    includeServerIds: JSON.parse(row.include_json) as string[],
    excludeServerIds: JSON.parse(row.exclude_json) as string[],
    revision: row.revision,
    createdBy: row.created_by,
    confirmedAt: row.confirmed_at,
  };
}

export async function requireSavedTarget(db: Kysely<Database>, id: string) {
  const row = await db
    .selectFrom('saved_targets')
    .selectAll()
    .where('id', '=', id)
    .executeTakeFirst();
  if (!row) throw new NotFoundException('常用目标已被删除或不存在，请重新选择');
  return row;
}

@Controller('saved-targets')
@Roles('ADMIN', 'OPERATOR')
export class SavedTargetsController {
  constructor(
    private readonly database: DatabaseService,
    private readonly audit: AuditService,
  ) {}

  @Get() async list() {
    return (
      await this.database.db
        .selectFrom('saved_targets')
        .select([
          'id',
          'name',
          'tags_json',
          'include_json',
          'exclude_json',
          'revision',
          'created_by',
          'confirmed_at',
        ])
        .orderBy('name')
        .orderBy('id')
        .execute()
    ).map(ruleView);
  }
  @Post() create(@Body() rule: TargetRule, @Req() req: AuthRequest) {
    return this.save(rule, req.user);
  }
  @Patch(':id') update(
    @Param('id', ParseUUIDPipe) id: string,
    @Body() rule: UpdateTargetRule,
    @Req() req: AuthRequest,
  ) {
    return this.save(rule, req.user, id, rule.expectedRevision);
  }
  private async save(rule: TargetRule, actor: CurrentUser, id?: string, revision?: number) {
    const name = rule.name.trim();
    const tags = [...new Set((rule.tags ?? []).map((t) => t.trim()))].sort();
    const includes = [...new Set(rule.includeServerIds ?? [])].sort();
    const excludes = [...new Set(rule.excludeServerIds ?? [])].sort();
    if (!name || tags.includes('') || (!tags.length && !includes.length))
      throw new BadRequestException('请填写名称，并选择至少一个标签或包含的服务器');
    return this.database.db.transaction().execute(async (tx) => {
      await lockProjectGraph(tx);
      if (id) {
        const row = await requireSavedTarget(tx, id);
        this.checkAuthor(row, actor);
        if (row.revision !== revision) throw new ConflictException('条件已被修改，请刷新后再编辑');
      }
      const explicit = [...new Set([...includes, ...excludes])];
      if (explicit.length) {
        const known = await tx
          .selectFrom('servers')
          .select('id')
          .where('id', 'in', explicit)
          .execute();
        if (known.length !== explicit.length)
          throw new BadRequestException('包含或排除的服务器不存在');
      }
      const fields = {
        name,
        tags_json: JSON.stringify(tags),
        include_json: JSON.stringify(includes),
        exclude_json: JSON.stringify(excludes),
      };
      const row = id
        ? await tx
            .updateTable('saved_targets')
            .set({ ...fields, revision: revision! + 1 })
            .where('id', '=', id)
            .returningAll()
            .executeTakeFirstOrThrow()
        : await tx
            .insertInto('saved_targets')
            .values({
              ...fields,
              id: randomUUID(),
              revision: 1,
              created_by: actor.id,
              confirmed_at: null,
              confirmed_json: null,
            })
            .returningAll()
            .executeTakeFirstOrThrow();
      await this.audit.record(
        actor.id,
        id ? 'saved_target.update' : 'saved_target.create',
        'saved_target',
        row.id,
        { revision: row.revision },
        tx,
      );
      return ruleView(row);
    });
  }
  @Delete(':id') async remove(@Param('id', ParseUUIDPipe) id: string, @Req() req: AuthRequest) {
    await this.database.db.transaction().execute(async (tx) => {
      await lockProjectGraph(tx);
      this.checkAuthor(await requireSavedTarget(tx, id), req.user);
      await tx.deleteFrom('saved_targets').where('id', '=', id).execute();
      await this.audit.record(req.user.id, 'saved_target.delete', 'saved_target', id, {}, tx);
    });
  }
  private checkAuthor(row: SavedTargetsTable, actor: CurrentUser) {
    if (actor.role !== 'ADMIN' && row.created_by !== actor.id)
      throw new ForbiddenException('仅创建者和管理员可管理此常用目标');
  }
}
