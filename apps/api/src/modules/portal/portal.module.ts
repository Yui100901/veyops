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
import { IsIn, IsOptional, IsString, IsUUID, MaxLength } from 'class-validator';
import { sql } from 'kysely';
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
    const inScope = active.select('id');
    const [projectRows, serviceRows, addresses] = await Promise.all([
      active.select(['id', 'name', 'slug', 'tags_json']).orderBy('name').orderBy('id').execute(),
      db
        .selectFrom('services')
        .select(['id', 'name', 'project_id'])
        .where('project_id', 'in', inScope)
        .where('archived_at', 'is', null)
        .$if(Boolean(filters.serviceId), (query) => query.where('id', '=', filters.serviceId!))
        .orderBy('name')
        .orderBy('id')
        .execute(),
      projectAddressLinks(db)
        .where('service.project_id', 'in', inScope)
        .$if(Boolean(filters.serviceId), (query) =>
          query.where('service.id', '=', filters.serviceId!),
        )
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
    const tags = new Set<string>();
    const projects = projectRows.flatMap(({ id, name, slug, tags_json }) => {
      const labels = JSON.parse(tags_json) as string[];
      for (const label of labels) tags.add(label);
      if (filters.tag && !labels.includes(filters.tag)) return [];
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
    const flowService =
      this.database.client === 'postgres'
        ? sql<string>`cast(r.inputs_json as jsonb) #>> '{simplified,serviceId}'`
        : sql<string>`json_extract(r.inputs_json,'$.simplified.serviceId')`;
    // A release flow may fail before its shell task is dispatched. The immutable run snapshot
    // records its selected service and server as soon as the run is submitted.
    const releaseRuns = db
      .selectFrom('execution_flow_runs as r')
      .innerJoin('services as s', (j) =>
        j.onRef('s.project_id', '=', 'r.project_id').on('s.id', '=', flowService),
      )
      .where('s.archived_at', 'is', null)
      .where('r.project_id', 'in', inScope)
      .where('r.deleted_at', 'is', null)
      .$if(!!filters.serviceId, (q) => q.where('s.id', '=', filters.serviceId!))
      .where((eb) =>
        eb.exists(
          eb
            .selectFrom('execution_node_runs as n')
            .select('n.id')
            .whereRef('n.run_id', '=', 'r.id')
            .where('n.node_type', '=', 'SHELL'),
        ),
      )
      .select([
        'r.id',
        's.id as serviceId',
        'r.execution_server_id as serverId',
        'r.flow_name as name',
        'r.status',
        'r.created_at as startedAt',
        'r.finished_at as finishedAt',
      ])
      .select(({ fn }) =>
        fn
          .agg<number>('row_number', [])
          .over((w) =>
            w
              .partitionBy(['s.id', 'r.execution_server_id'])
              .orderBy('r.created_at', 'desc')
              .orderBy('r.id', 'desc'),
          )
          .as('priority'),
      );
    const [heads, observations, attempts] = await Promise.all([
      serviceDeliveryHeads(
        db,
        projects.flatMap(({ services }) => services.map(({ id }) => id)),
      ),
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
      db
        .selectFrom(releaseRuns.as('history'))
        .selectAll()
        .where('priority', '=', 1)
        .orderBy('startedAt', 'desc')
        .execute(),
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
    return {
      projects: projects.flatMap((project) => {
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
                  targets: targets.map(
                    ({ current, health, healthObservedAt, lastAttempt, at }) => ({
                      current,
                      health,
                      healthObservedAt,
                      lastAttempt,
                      at,
                    }),
                  ),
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
      }),
      tags: [...tags].sort((left, right) => left.localeCompare(right)),
    };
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
