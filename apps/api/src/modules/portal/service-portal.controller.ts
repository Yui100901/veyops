import {
  Controller,
  Delete,
  Get,
  NotFoundException,
  Param,
  ParseUUIDPipe,
  Put,
  Query,
  Req,
} from '@nestjs/common';
import { Type } from 'class-transformer';
import { IsIn, IsInt, IsOptional, IsString, IsUUID, Max, MaxLength, Min } from 'class-validator';
import { sql, type Kysely, type RawBuilder } from 'kysely';
import { DatabaseService } from '../../core/database/database.service';
import type { Database } from '../../core/database/schema';
import type { AuthRequest } from '../auth/auth.guard';
import { graphUnscopedArtifactServiceSlug } from '../pipelines/delivery-execution-profile';
import { projectAddressDto, projectAddressLinks } from '../projects/project-card-data';
import { operationProjectId } from '../projects/project-guards';

class SearchPage {
  @IsOptional() @Type(() => Number) @IsInt() @Min(1) @Max(2147483647) page?: number;
  @IsOptional() @IsString() @MaxLength(160) q?: string;
}

class ServicePortalQuery extends SearchPage {
  @IsOptional() @Type(() => Number) @IsInt() @Min(1) @Max(50) pageSize?: number;
  @IsOptional() @IsUUID() projectId?: string;
  @IsOptional() @IsString() @MaxLength(64) tag?: string;
  @IsOptional() @IsIn(['true', 'false']) favorites?: string;
}

class PortalOptionsQuery extends SearchPage {
  @IsIn(['projects', 'tags']) kind!: 'projects' | 'tags';
}

// All signed-in roles can read active project services under the existing resource policy.
// Use the same scope to list, filter, and validate favorite writes.
function visibleServices(db: Kysely<Database>) {
  return db
    .selectFrom('services as s')
    .innerJoin('projects as p', 'p.id', 's.project_id')
    .where('s.archived_at', 'is', null)
    .where('p.deleted_at', 'is', null)
    .where('s.slug', '!=', graphUnscopedArtifactServiceSlug)
    .where('p.id', '!=', operationProjectId);
}

function contains(field: RawBuilder<unknown>, text: string) {
  const pattern = '%' + text.replace(/[!%_]/g, '!$&') + '%';
  return sql<boolean>`lower(${field}) like lower(${pattern}) escape '!'`;
}

function resultPage(total: number, requestedPage: number | undefined, pageSize: number) {
  const page = Math.min(requestedPage ?? 1, Math.max(1, Math.ceil(total / pageSize)));
  return { page, pageSize, total };
}

@Controller('service-portal')
export class ServicePortalController {
  constructor(private readonly database: DatabaseService) {}

  private tagValues() {
    return this.database.client === 'postgres'
      ? sql<{ value: string }>`jsonb_array_elements_text(cast(p.tags_json as jsonb))`
      : sql<{ value: string }>`json_each(p.tags_json)`;
  }

  @Get()
  async list(@Query() filters: ServicePortalQuery, @Req() req: AuthRequest) {
    const db = this.database.db;
    const queryText = filters.q?.trim();
    const filtered = visibleServices(db)
      .leftJoin('service_portal_favorites as f', (join) =>
        join.onRef('f.service_id', '=', 's.id').on('f.user_id', '=', req.user.id),
      )
      .$if(filters.favorites === 'true', (q) => q.where('f.user_id', 'is not', null))
      .$if(!!filters.projectId, (q) => q.where('p.id', '=', filters.projectId!))
      .$if(!!filters.tag, (q) =>
        q.where(sql<boolean>`exists (
        select 1 from ${this.tagValues()} as labels where labels.value = ${filters.tag}
      )`),
      )
      .$if(!!queryText, (q) =>
        q.where((eb) =>
          eb.or([
            contains(sql.ref('s.name'), queryText!),
            contains(sql.ref('p.name'), queryText!),
            eb.exists(
              eb
                .selectFrom('service_addresses as a')
                .select('a.id')
                .whereRef('a.service_id', '=', 's.id')
                .where(contains(sql.ref('a.name'), queryText!)),
            ),
          ]),
        ),
      );
    const { n } = await filtered
      .select((eb) => eb.fn.countAll<number>().as('n'))
      .executeTakeFirstOrThrow();
    const page = resultPage(Number(n), filters.page, filters.pageSize ?? 12);
    const services = await filtered
      .select([
        's.id',
        's.name',
        'p.id as projectId',
        'p.name as projectName',
        'p.tags_json as tagsJson',
        'f.user_id as favoriteUser',
      ])
      .orderBy('p.name')
      .orderBy('p.id')
      .orderBy('s.name')
      .orderBy('s.id')
      .limit(page.pageSize)
      .offset((page.page - 1) * page.pageSize)
      .execute();
    const rows = services.length
      ? await projectAddressLinks(db)
          .where(
            'service.id',
            'in',
            services.map((s) => s.id),
          )
          .orderBy('address.id')
          .execute()
      : [];
    const asLink = (address: ReturnType<typeof projectAddressDto>) => ({
      id: address.id,
      name: address.name,
      url: address.url,
      probe: address.probe,
    });
    const links = new Map<string, ReturnType<typeof asLink>[]>();
    for (const address of rows.map(projectAddressDto)) {
      const current = links.get(address.serviceId);
      if (current) current.push(asLink(address));
      else links.set(address.serviceId, [asLink(address)]);
    }
    return {
      ...page,
      items: services.map(({ tagsJson, favoriteUser, ...s }) => ({
        ...s,
        tags: JSON.parse(tagsJson) as string[],
        favorite: favoriteUser !== null,
        addresses: links.get(s.id) ?? [],
      })),
    };
  }

  @Get('options')
  async options(@Query() filters: PortalOptionsQuery) {
    const db = this.database.db;
    const projects = visibleServices(db)
      .select(['p.id', 'p.name', 'p.tags_json'])
      .distinct()
      .as('p');
    const choices =
      filters.kind === 'tags'
        ? db
            .selectFrom(projects)
            .crossJoin(this.tagValues().as('labels'))
            .select(['labels.value as id', 'labels.value as name'])
            .distinct()
        : db.selectFrom(projects).select(['p.id', 'p.name']);
    const text = filters.q?.trim();
    const result = db
      .selectFrom(choices.as('choice'))
      .$if(!!text, (q) => q.where(contains(sql.ref('choice.name'), text!)));
    const { n } = await result
      .select((eb) => eb.fn.countAll<number>().as('n'))
      .executeTakeFirstOrThrow();
    const page = resultPage(Number(n), filters.page, 30);
    const items = await result
      .selectAll()
      .orderBy('name')
      .orderBy('id')
      .limit(page.pageSize)
      .offset((page.page - 1) * page.pageSize)
      .execute();
    return { ...page, items };
  }

  @Put('favorites/:id')
  async favorite(@Param('id', ParseUUIDPipe) id: string, @Req() req: AuthRequest) {
    const db = this.database.db;
    const row = await db
      .insertInto('service_portal_favorites')
      .columns(['user_id', 'service_id'])
      .expression(
        visibleServices(db)
          .where('s.id', '=', id)
          .select([sql<string>`${req.user.id}`.as('user_id'), 's.id as service_id']),
      )
      .onConflict((c) =>
        c
          .columns(['user_id', 'service_id'])
          .doUpdateSet((eb) => ({ service_id: eb.ref('excluded.service_id') })),
      )
      .returning('service_id')
      .executeTakeFirst();
    if (!row) throw new NotFoundException('服务不存在或已归档');
    return { favorite: true };
  }

  @Delete('favorites/:id')
  async unfavorite(@Param('id', ParseUUIDPipe) id: string, @Req() req: AuthRequest) {
    await this.database.db
      .deleteFrom('service_portal_favorites')
      .where('user_id', '=', req.user.id)
      .where('service_id', '=', id)
      .execute();
    return { favorite: false };
  }
}
