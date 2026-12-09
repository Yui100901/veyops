import {
  Controller,
  Get,
  Injectable,
  Module,
  NotFoundException,
  Param,
  ParseUUIDPipe,
  Query,
} from '@nestjs/common';
import { Type } from 'class-transformer';
import { IsIn, IsInt, IsOptional, IsString, IsUUID, Max, MaxLength, Min } from 'class-validator';
import { sql } from 'kysely';
import { releaseHostKey, releaseServiceField } from '../../core/database/flow-catalog-indexes';
import { DatabaseService } from '../../core/database/database.service';
import {
  serviceDeliveryAbnormal,
  serviceDeliveryHeads,
  serviceDeliveryStatus,
} from '../deployments/service-delivery-status';
import { projectAddressDto, projectAddressLinks } from '../projects/project-card-data';
import { operationProjectId } from '../projects/project-guards';
import { monitorLocations } from '../service-logs/monitor-activity';
import { ServicePortalController } from './service-portal.controller';

class PortalQuery {
  @IsOptional() @Type(() => Number) @IsInt() @Min(1) @Max(2147483647) page?: number;
  @IsOptional() @Type(() => Number) @IsInt() @Min(1) @Max(50) pageSize?: number;
  @IsOptional() @IsString() @MaxLength(160) q?: string;
  @IsOptional() @IsString() @MaxLength(64) tag?: string;
  @IsOptional() @IsUUID() projectId?: string;
  @IsOptional() @IsUUID() serviceId?: string;
  @IsOptional() @IsIn(['true', 'false']) abnormal?: 'true' | 'false';
}

@Injectable()
export class PortalService {
  constructor(private readonly database: DatabaseService) {}

  async list(filters: PortalQuery) {
    const db = this.database.db;
    const active = db
      .selectFrom('projects')
      .where('deleted_at', 'is', null)
      .where('id', '!=', operationProjectId)
      .$if(Boolean(filters.projectId), (query) => query.where('id', '=', filters.projectId!));
    const allTags = await active.select('tags_json').distinct().execute();
    const tags = [
      ...new Set(allTags.flatMap(({ tags_json }) => JSON.parse(tags_json) as string[])),
    ].sort((left, right) => left.localeCompare(right));
    const tagList =
      this.database.client === 'postgres'
        ? sql`jsonb_array_elements_text(cast(projects.tags_json as jsonb)) as labels(value)`
        : sql`json_each(projects.tags_json) as labels`;
    const queryText = filters.q?.trim().toLocaleLowerCase() ?? '';
    const pattern = '%' + queryText.replace(/[!%_]/g, '!$&') + '%';
    const candidates = active
      .$if(!!filters.tag, (q) =>
        q.where(
          sql<boolean>`exists (select 1 from ${tagList} where labels.value = ${filters.tag})`,
        ),
      )
      .$if(!!filters.serviceId, (q) =>
        q.where((eb) =>
          eb.exists(
            eb
              .selectFrom('services as srv')
              .select('srv.id')
              .whereRef('srv.project_id', '=', 'projects.id')
              .where('srv.archived_at', 'is', null)
              .where('srv.id', '=', filters.serviceId!),
          ),
        ),
      )
      .$if(!!queryText, (q) => {
        // SQLite LOWER only folds ASCII. The exact search below also handles Unicode and
        // server-bound URLs, whose displayed host may differ from the saved URL.
        const contains = (value: ReturnType<typeof sql.ref>) =>
          this.database.client === 'sqlite'
            ? sql<boolean>`(lower(${value}) like ${pattern} escape '!' or ${value} glob '*[^ -~]*')`
            : sql<boolean>`(lower(${value}) like ${pattern} escape '!' or octet_length(${value}) <> length(${value}))`;
        return q.where((eb) =>
          eb.or([
            contains(sql.ref('projects.name')),
            contains(sql.ref('projects.slug')),
            sql<boolean>`exists (select 1 from ${tagList} where ${contains(sql.ref('labels.value'))})`,
            eb.exists(
              eb
                .selectFrom('services as srv')
                .leftJoin('service_addresses as a', 'a.service_id', 'srv.id')
                .select('srv.id')
                .whereRef('srv.project_id', '=', 'projects.id')
                .where('srv.archived_at', 'is', null)
                .$if(!!filters.serviceId, (s) => s.where('srv.id', '=', filters.serviceId!))
                .where((s) =>
                  s.or([
                    contains(sql.ref('srv.name')),
                    contains(sql.ref('a.name')),
                    contains(sql.ref('a.url')),
                    s('a.binding_server_id', 'is not', null),
                  ]),
                ),
            ),
          ]),
        );
      });
    const ordered = candidates
      .select(['id', 'name', 'slug', 'tags_json'])
      .orderBy('name')
      .orderBy('id');
    const paginated = filters.page !== undefined || filters.pageSize !== undefined;
    const pageSize = filters.pageSize ?? 10;
    const requested = filters.page ?? 1;
    const pageFor = (total: number) =>
      Math.min(requested, Math.max(1, Math.ceil(total / pageSize)));

    if (paginated && !queryText && filters.abnormal !== 'true') {
      const count = await candidates
        .select((eb) => eb.fn.countAll<number>().as('count'))
        .executeTakeFirstOrThrow();
      const total = Number(count.count);
      const page = pageFor(total);
      const rows = await ordered
        .limit(pageSize)
        .offset((page - 1) * pageSize)
        .execute();
      const projects = await this.withStatus(await this.cards(rows, filters), filters);
      return { projects, tags, total, page, pageSize };
    }
    if (!paginated) {
      const projects = await this.withStatus(
        await this.cards(await ordered.execute(), filters),
        filters,
      );
      return { projects, tags };
    }
    // Exact search resolves live address bindings, and the abnormal filter uses the same
    // delivery/monitor evidence as the cards. Count all matches without retaining other pages.
    let total = 0;
    let requestedRows: Awaited<ReturnType<PortalService['cards']>> = [];
    let lastRows: typeof requestedRows = [];
    let cursor: { name: string; id: string } | undefined;
    for (;;) {
      const after = cursor;
      const rows = await ordered
        .$if(!!after, (q) =>
          q.where((eb) =>
            eb.or([
              eb('name', '>', after!.name),
              eb.and([eb('name', '=', after!.name), eb('id', '>', after!.id)]),
            ]),
          ),
        )
        .limit(50)
        .execute();
      if (!rows.length) break;
      const cards = await this.cards(rows, filters);
      const matching = filters.abnormal === 'true' ? await this.withStatus(cards, filters) : cards;
      for (const card of matching) {
        if (total % pageSize === 0) lastRows = [];
        lastRows.push(card);
        if (Math.floor(total / pageSize) + 1 === requested) requestedRows.push(card);
        total++;
      }
      cursor = rows[rows.length - 1];
      if (rows.length < 50) break;
    }
    const page = pageFor(total);
    if (page !== requested) requestedRows = lastRows;
    const projects =
      filters.abnormal === 'true' ? requestedRows : await this.withStatus(requestedRows, filters);
    return { projects, tags, total, page, pageSize };
  }

  private async cards(
    projectRows: { id: string; name: string; slug: string; tags_json: string }[],
    filters: PortalQuery,
  ) {
    if (!projectRows.length) return [];
    const db = this.database.db;
    const ids = projectRows.map(({ id }) => id);
    const [serviceRows, addresses] = await Promise.all([
      db
        .selectFrom('services')
        .select(['id', 'name', 'project_id'])
        .where('project_id', 'in', ids)
        .where('archived_at', 'is', null)
        .$if(!!filters.serviceId, (q) => q.where('id', '=', filters.serviceId!))
        .orderBy('name')
        .orderBy('id')
        .execute(),
      projectAddressLinks(db)
        .where('service.project_id', 'in', ids)
        .$if(!!filters.serviceId, (q) => q.where('service.id', '=', filters.serviceId!))
        .execute(),
    ]);
    const byService = new Map<string, Pick<ReturnType<typeof projectAddressDto>, 'id' | 'name' | 'url' | 'probe'>[]>();
    for (const { serviceId, id, name, url, probe } of addresses.map(projectAddressDto)) {
      const links = byService.get(serviceId);
      const item = { id, name, url, ...(probe && { probe }) };
      if (links) links.push(item);
      else byService.set(serviceId, [item]);
    }
    const byProject = new Map<string, typeof serviceRows>();
    for (const service of serviceRows) {
      const services = byProject.get(service.project_id);
      if (services) services.push(service);
      else byProject.set(service.project_id, [service]);
    }
    const q = filters.q?.trim().toLocaleLowerCase() || '';
    const matches = (...values: string[]) =>
      values.some((value) => value.toLocaleLowerCase().includes(q));
    return projectRows.flatMap(({ id, name, slug, tags_json }) => {
      const labels = JSON.parse(tags_json) as string[];
      const projectMatches = matches(name, slug, ...labels);
      const services = (byProject.get(id) ?? []).flatMap(({ id: serviceId, name: serviceName }) => {
        const links = byService.get(serviceId) ?? [];
        return projectMatches ||
          matches(serviceName, ...links.flatMap(({ name, url }) => [name, url]))
          ? [{ id: serviceId, name: serviceName, addresses: links }]
          : [];
      });
      return services.length || (projectMatches && !filters.serviceId)
        ? [{ id, name, slug, tags: labels, services }]
        : [];
    });
  }

  private async withStatus(
    projects: Awaited<ReturnType<PortalService['cards']>>,
    filters: PortalQuery,
  ) {
    if (!projects.length) return [];
    const db = this.database.db;
    const inScope = projects.map(({ id }) => id);
    const serviceIds = projects.flatMap(({ services }) => services.map(({ id }) => id));
    const [heads, observations, attempts] = await Promise.all([
      serviceDeliveryHeads(db, serviceIds),
      monitorLocations(db)
        .leftJoin('service_monitor_observations as o', 'o.location_id', 'l.id')
        .where('m.project_id', 'in', inScope)
        .where('l.removed_at', 'is', null)
        .where('h.is_active', '=', 1)
        .where('l.monitor_enabled', '=', 1)
        .$if(!!filters.serviceId, (q) => q.where('m.service_id', '=', filters.serviceId!))
        .select([
          'm.service_id as serviceId',
          'm.id as monitorId',
          'l.id as locationId',
          'h.name as serverName',
          'l.type',
          'o.status',
          'o.message',
          'o.checked_at as checkedAt',
        ])
        .orderBy('h.name')
        .orderBy('l.id')
        .execute(),
      this.recentReleaseAttempts(serviceIds),
    ]);
    const byFlow = new Map<string, typeof attempts>();
    for (const row of attempts) {
      const entries = byFlow.get(row.serviceId) ?? [];
      entries.push(row);
      byFlow.set(row.serviceId, entries);
    }
    const runtime = new Map<string, typeof observations>();
    for (const row of observations) {
      if (!row.serviceId) continue;
      const entries = runtime.get(row.serviceId) ?? [];
      entries.push(row);
      runtime.set(row.serviceId, entries);
    }
    const byDelivery = new Map<
      string,
      {
        serverId: string;
        current: string | null;
        health: string | null;
        healthObservedAt: number | null;
        lastAttempt: string;
        at: number | null;
      }[]
    >();
    for (const { serviceId, serverId, current, latestAttempt } of heads) {
      const summary = {
        serverId,
        current: current?.status ?? null,
        health: current?.healthStatus ?? null,
        healthObservedAt: current?.healthObservedAt ?? null,
        lastAttempt: latestAttempt.status,
        at: latestAttempt.finishedAt ?? latestAttempt.startedAt,
      };
      const entries = byDelivery.get(serviceId);
      if (entries) entries.push(summary);
      else byDelivery.set(serviceId, [summary]);
    }
    return projects.flatMap((project) => {
      const services = project.services.flatMap((service) => {
        const targets = byDelivery.get(service.id) ?? [];
        const flowAttempts = (byFlow.get(service.id) ?? []).filter(
          (r) =>
            !targets.some(
              (t) => t.serverId === r.serverId && (t.at ?? 0) >= (r.finishedAt ?? r.startedAt),
            ),
        );
        const locations = (runtime.get(service.id) ?? []).map((row) => ({
          ...row,
          status: row.status ?? 'PENDING',
          stale: row.checkedAt !== null && Number(row.checkedAt) < Date.now() - 120_000,
        }));
        const abnormal =
          targets.some((t) =>
            serviceDeliveryAbnormal(
              flowAttempts.some((r) => r.serverId === t.serverId)
                ? { ...t, lastAttempt: 'SUCCESS' }
                : t,
            ),
          ) ||
          flowAttempts.some((r) =>
            serviceDeliveryAbnormal({ current: null, health: null, lastAttempt: r.status }),
          ) ||
          locations.some((l) => !['PENDING', 'RUNNING'].includes(l.status));
        return filters.abnormal === 'true' && !abnormal
          ? []
          : [
              {
                ...service,
                targets: targets.map(({ current, health, healthObservedAt, lastAttempt, at }) => ({
                  current,
                  health,
                  healthObservedAt,
                  lastAttempt,
                  at,
                })),
                locations,
                flowAttempts: flowAttempts.map(({ id, name, status, startedAt, finishedAt }) => ({
                  id,
                  name,
                  status,
                  startedAt,
                  finishedAt,
                })),
                abnormal,
              },
            ];
      });
      return filters.abnormal === 'true' && !services.length ? [] : [{ ...project, services }];
    });
  }

  private async recentReleaseAttempts(serviceIds: string[]) {
    if (!serviceIds.length) return [];
    const db = this.database.db;
    const service = releaseServiceField(db, 'r.inputs_json');
    const host = releaseHostKey('r.execution_server_id');
    const scope = sql`r.project_id = t.project and (${service}) = t.service and r.deleted_at is null`;
    // A historical target may already have been removed from the server registry. Walk the
    // next distinct indexed host per service, then read its newest run with a shell step.
    const topRun = sql`
      from execution_flow_runs r where ${scope} and ${host} = t.host and exists (
        select 1 from execution_node_runs n where n.run_id = r.id and n.node_type = 'SHELL'
      ) order by r.created_at desc, r.id desc limit 1`;
    const latest =
      this.database.client === 'postgres'
        ? sql`cross join lateral (select r.id, r.execution_server_id, r.flow_name, r.status, r.created_at, r.finished_at ${topRun}) a`
        : sql`join execution_flow_runs a on a.id = (select r.id ${topRun})`;
    const result = await sql<{
      id: string;
      serviceId: string;
      serverId: string | null;
      name: string;
      status: string;
      startedAt: number;
      finishedAt: number | null;
    }>`
      with recursive targets(project, service, host) as (
        select project_id, id, cast('0' as text) from services where id in (${sql.join(serviceIds)})
        union all
        select t.project, t.service, (
          select ${host} from execution_flow_runs r
          where ${scope} and ${host} > t.host order by ${host} limit 1
        ) from targets t where t.host is not null
      )
      select a.id, t.service as "serviceId", a.execution_server_id as "serverId", a.flow_name as name,
        a.status, a.created_at as "startedAt", a.finished_at as "finishedAt"
      from targets t ${latest}
      where t.host is not null order by a.created_at desc, a.id desc
    `.execute(db);
    return result.rows;
  }

  async delivery(projectId: string, serviceId: string) {
    const db = this.database.db;
    const service = await db
      .selectFrom('services as service')
      .innerJoin('projects as project', 'project.id', 'service.project_id')
      .select('service.id')
      .where('service.id', '=', serviceId)
      .where('project.id', '=', projectId)
      .where('project.deleted_at', 'is', null)
      .where('service.archived_at', 'is', null)
      .executeTakeFirst();
    if (!service) throw new NotFoundException('项目服务不存在或已归档');
    return serviceDeliveryStatus(db, service.id);
  }
}

@Controller(['project-catalog', 'portal'])
class PortalController {
  constructor(private readonly service: PortalService) {}

  @Get() list(@Query() filters: PortalQuery) {
    return this.service.list(filters);
  }
}

@Controller('projects/:id/services/:serviceId/delivery-status')
class ServiceDeliveryStatusController {
  constructor(private readonly portal: PortalService) {}

  @Get() get(
    @Param('id', ParseUUIDPipe) projectId: string,
    @Param('serviceId', ParseUUIDPipe) serviceId: string,
  ) {
    return this.portal.delivery(projectId, serviceId);
  }
}

@Module({
  controllers: [PortalController, ServiceDeliveryStatusController, ServicePortalController],
  providers: [PortalService],
})
export class PortalModule {}
