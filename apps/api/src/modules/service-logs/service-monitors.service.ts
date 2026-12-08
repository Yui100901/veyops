import {
  BadRequestException,
  ConflictException,
  Injectable,
  NotFoundException,
} from '@nestjs/common';
import { randomUUID } from 'node:crypto';
import type { Kysely, Transaction } from 'kysely';
import type { Database } from '../../core/database/schema';
import { DatabaseService } from '../../core/database/database.service';
import { AuditService } from '../audit/audit.service';
import { lockProjectGraph } from '../projects/project-guards';
import {
  collectionSettings,
  MonitorLocationInput,
  replaceMonitorLocations,
} from './service-log-config';
import { ServiceMonitorObservations } from './service-monitor-observations.service';
import { suppressServiceDiscovery } from './project-service-deployment';
import { preserveHostIncidents } from './monitor-incident-removal';
import { emptyObservation } from './runtime-observation';
import type { MonitorSelector } from './monitor-selector';

interface MonitorInput {
  name?: string;
  locations?: MonitorLocationInput[];
  projectId?: string;
  serviceId?: string;
  expectedRevision?: number;
}
function title(value: string) {
  if (!value.trim()) throw new BadRequestException('请输入监控名称');
  return value.trim();
}

@Injectable()
export class ServiceMonitorsService {
  constructor(
    private readonly store: DatabaseService,
    private readonly audit: AuditService,
    private readonly observations: ServiceMonitorObservations,
  ) {}

  private active(db: Kysely<Database>) {
    return db
      .selectFrom('service_monitors as m')
      .leftJoin('services as s', 's.id', 'm.service_id')
      .leftJoin('projects as p', 'p.id', 'm.project_id')
      .select([
        'm.id',
        'm.name',
        'm.project_id as projectId',
        'm.service_id as serviceId',
        'm.runtime_name as runtimeName',
        'm.revision',
        's.name as serviceName',
        'p.name as projectName',
      ])
      .where('s.archived_at', 'is', null)
      .where('p.deleted_at', 'is', null);
  }
  private projectService(db: Kysely<Database>, id: string) {
    return db
      .selectFrom('services as s')
      .innerJoin('projects as p', 'p.id', 's.project_id')
      .select(['s.id', 's.name', 's.runtime_name', 's.project_id', 'p.name as projectName'])
      .where('s.id', '=', id)
      .where('s.archived_at', 'is', null)
      .where('p.deleted_at', 'is', null)
      .executeTakeFirst();
  }
  private async resources(id?: string) {
    const db = this.store.db;
    const monitors = await this.active(db)
      .$if(id !== undefined, (q) => q.where('m.id', '=', id!))
      .orderBy('m.name')
      .orderBy('m.id')
      .execute();
    const found = await db
      .selectFrom('service_log_sources as src')
      .innerJoin('service_monitors as m', 'm.id', 'src.monitor_id')
      .innerJoin('servers as h', 'h.id', 'src.server_id')
      .leftJoin('services as s', 's.id', 'm.service_id')
      .leftJoin('projects as p', 'p.id', 'm.project_id')
      .select([
        'src.id',
        'src.monitor_id',
        'src.server_id as serverId',
        'h.name as serverName',
        'src.type',
        'src.selector_json',
        'src.enabled',
        'src.monitor_enabled',
        'src.alerts_enabled',
      ])
      .where('src.removed_at', 'is', null)
      .where('s.archived_at', 'is', null)
      .where('p.deleted_at', 'is', null)
      .$if(id !== undefined, (q) => q.where('m.id', '=', id!))
      .orderBy('h.name')
      .orderBy('src.id')
      .execute();
    const observations = await this.observations.forLocations(found.map((r) => r.id));
    const locations = found.map((r) => ({
      id: r.id,
      monitorId: r.monitor_id,
      serverId: r.serverId,
      serverName: r.serverName,
      type: r.type,
      selector: JSON.parse(r.selector_json) as MonitorSelector,
      logsEnabled: Boolean(r.enabled),
      monitorEnabled: Boolean(r.monitor_enabled),
      alertsEnabled: Boolean(r.alerts_enabled),
      observation: observations.get(r.id) ?? emptyObservation(),
    }));
    const grouped = new Map<string, typeof locations>();
    for (const location of locations) {
      const group = grouped.get(location.monitorId);
      if (group) group.push(location);
      else grouped.set(location.monitorId, [location]);
    }
    return monitors.map((m) => ({ ...m, locations: grouped.get(m.id) ?? [] }));
  }
  async list() {
    return { items: await this.resources() };
  }
  async get(id: string) {
    const [monitor] = await this.resources(id);
    if (monitor) return monitor;
    const service = await this.projectService(this.store.db, id);
    if (!service) throw new NotFoundException('监控资源不存在或已归档');
    return {
      id,
      name: service.name,
      projectId: service.project_id,
      serviceId: id,
      projectName: service.projectName,
      serviceName: service.name,
      runtimeName: service.runtime_name,
      revision: 0,
      locations: [],
    };
  }
  private async projectConfig(
    tx: Transaction<Database>,
    id: string,
    locations: MonitorLocationInput[],
  ) {
    await tx
      .updateTable('services')
      .set((eb) => ({
        log_settings_json: JSON.stringify(collectionSettings(locations)),
        revision: eb('revision', '+', 1),
        updated_at: Date.now(),
      }))
      .where('id', '=', id)
      .execute();
  }
  async save(input: MonitorInput, userId: string, editId?: string) {
    if (Boolean(input.projectId) !== Boolean(input.serviceId))
      throw new BadRequestException('关联项目服务需要同时指定项目和服务');
    const id = editId ?? input.serviceId ?? randomUUID();
    await this.store.db.transaction().execute(async (tx) => {
      // Settings are writable through both the project and global monitor editors.
      await lockProjectGraph(tx);
      const old = await this.active(tx).where('m.id', '=', id).executeTakeFirst();
      if (old && (!editId || old.revision !== input.expectedRevision))
        throw new ConflictException('监控配置已存在或已更改，请重新载入');
      const service = await this.projectService(tx, id);
      if (
        (input.serviceId && service?.project_id !== input.projectId) ||
        (editId && !old && !service)
      )
        throw new NotFoundException('监控资源或关联的项目服务不存在');
      if (!old && editId && input.expectedRevision !== 0)
        throw new ConflictException('监控配置已更改');
      const name = title(input.name ?? old?.name ?? service?.name ?? '');
      const monitor = old
        ? await tx
            .updateTable('service_monitors')
            .set({ name, revision: old.revision + 1 })
            .where('id', '=', id)
            .where('revision', '=', old.revision)
            .returningAll()
            .executeTakeFirst()
        : await tx
            .insertInto('service_monitors')
            .values({
              id,
              name,
              revision: 1,
              project_id: service?.project_id ?? null,
              service_id: service?.id ?? null,
              runtime_name: service?.runtime_name ?? null,
            })
            .onConflict((c) => c.column('id').doNothing())
            .returningAll()
            .executeTakeFirst();
      if (!monitor) throw new ConflictException('监控配置已更改，请重新载入');
      if (input.locations) {
        const saved = await replaceMonitorLocations(tx, monitor, input.locations);
        if (service) await this.projectConfig(tx, service.id, saved);
      }
      await this.audit.record(
        userId,
        old ? 'service_monitor.update' : 'service_monitor.create',
        'service_monitor',
        id,
        { projectId: monitor.project_id, serviceId: monitor.service_id },
        tx,
      );
    });
    return this.get(id);
  }
  async remove(id: string, userId: string) {
    await this.store.db.transaction().execute(async (tx) => {
      await lockProjectGraph(tx);
      const row = await this.active(tx).where('m.id', '=', id).executeTakeFirst();
      if (!row) throw new NotFoundException('监控资源不存在或已归档');
      if (row.serviceId) {
        await suppressServiceDiscovery(tx, row.serviceId);
        await this.projectConfig(tx, row.serviceId, []);
      }
      await preserveHostIncidents(tx, id, this.store.client === 'postgres');
      await tx.deleteFrom('service_monitors').where('id', '=', id).execute();
      await this.audit.record(userId, 'service_monitor.delete', 'service_monitor', id, {}, tx);
    });
    return { id };
  }
}
