import { BadRequestException } from '@nestjs/common';
import { randomUUID } from 'node:crypto';
import type { Transaction } from 'kysely';
import { IsBoolean, IsIn, IsObject, IsOptional, IsUUID } from 'class-validator';
import type { Database } from '../../core/database/schema';
import { parseMonitorSelector, type MonitorSelector } from './monitor-selector';
import { pendingObservationRow } from './runtime-observation';

export type ServiceLogType = 'DOCKER' | 'SYSTEMD';
export class MonitorLocationInput {
  @IsOptional() @IsUUID() id?: string;
  @IsUUID() serverId!: string;
  @IsIn(['DOCKER', 'SYSTEMD']) type!: ServiceLogType;
  @IsObject() selector!: MonitorSelector;
  @IsBoolean() logsEnabled!: boolean;
  @IsBoolean() monitorEnabled!: boolean;
  @IsBoolean() alertsEnabled!: boolean;
}

export interface ServiceLogConfig {
  enabled: boolean;
  mode: ServiceLogType;
  serverIds: string[];
  locations?: MonitorLocationInput[];
}

export function configuredLocations(config: ServiceLogConfig): MonitorLocationInput[] {
  return (
    config.locations ??
    config.serverIds.map((serverId) => ({
      serverId,
      type: config.mode,
      selector: { kind: 'RUNTIME_NAME' },
      logsEnabled: config.enabled,
      monitorEnabled: config.enabled,
      alertsEnabled: config.enabled,
    }))
  );
}

export function collectionSettings(locations: MonitorLocationInput[]): ServiceLogConfig {
  const enabled = locations.filter((location) => location.logsEnabled);
  return {
    enabled: enabled.length > 0,
    mode: (enabled[0] ?? locations[0])?.type ?? 'DOCKER',
    serverIds: [...new Set(locations.map((location) => location.serverId))],
    locations,
  };
}

type Monitor = Database['service_monitors'];
const locationKey = (host: string, type: string, selector: string) =>
  JSON.stringify([host, type, selector]);

export async function insertMonitorLocation(
  tx: Transaction<Database>,
  monitor: Monitor,
  id: string,
  location: MonitorLocationInput,
  selectorJson: string,
  now: number,
) {
  await tx
    .insertInto('service_log_sources')
    .values({
      id,
      monitor_id: monitor.id,
      project_id: monitor.project_id,
      service_id: monitor.service_id,
      server_id: location.serverId,
      type: location.type,
      selector_json: selectorJson,
      enabled: Number(location.logsEnabled),
      monitor_enabled: Number(location.monitorEnabled),
      alerts_enabled: Number(location.alertsEnabled),
      read_from: now - 300_000,
      next_at: now,
      lease: null,
      lease_until: 0,
      attempted_at: null,
      succeeded_at: null,
      error: null,
      removed_at: null,
    })
    .execute();
  if (location.monitorEnabled)
    await tx
      .insertInto('service_monitor_observations')
      .values(pendingObservationRow(id, now))
      .execute();
}

export async function replaceMonitorLocations(
  tx: Transaction<Database>,
  monitor: Monitor,
  input: MonitorLocationInput[],
) {
  const now = Date.now();
  const previous = await tx
    .selectFrom('service_log_sources')
    .selectAll()
    .where('monitor_id', '=', monitor.id)
    .execute();
  const current = new Map(
    previous.map((row) => [locationKey(row.server_id, row.type, row.selector_json), row]),
  );
  const serverIds = [...new Set(input.map((location) => location.serverId))];
  const available = serverIds.length
    ? await tx
        .selectFrom('servers')
        .select(['id', 'is_active'])
        .where('id', 'in', serverIds)
        .execute()
    : [];
  const servers = new Map(available.map((s) => [s.id, Boolean(s.is_active)]));
  const kept = new Set<string>();
  const normalized: MonitorLocationInput[] = [];
  for (const location of input) {
    const { serverId, type, logsEnabled, monitorEnabled, alertsEnabled } = location;
    if (!servers.has(serverId) || (!servers.get(serverId) && (logsEnabled || monitorEnabled)))
      throw new BadRequestException('位置包含不存在或停用的服务器');
    if (alertsEnabled && !monitorEnabled)
      throw new BadRequestException('启用状态告警需要开启该位置的状态监控');
    const selector = parseMonitorSelector(location.selector, type, monitor.runtime_name);
    const selectorJson = JSON.stringify(selector);
    const key = locationKey(serverId, type, selectorJson);
    if (kept.has(key)) throw new BadRequestException('同一服务器上的监控匹配条件重复');
    kept.add(key);
    const old = current.get(key);
    const id = old?.id ?? randomUUID();
    const flags = {
      enabled: Number(logsEnabled),
      monitor_enabled: Number(monitorEnabled),
      alerts_enabled: Number(alertsEnabled),
    };
    if (old) {
      const reset = logsEnabled && !old.enabled;
      await tx
        .updateTable('service_log_sources')
        .set({
          ...flags,
          removed_at: null,
          ...(Boolean(old.enabled) !== logsEnabled && {
            next_at: now,
            lease: null,
            lease_until: 0,
            error: null,
          }),
          ...(reset && { read_from: now, attempted_at: null, succeeded_at: null }),
        })
        .where('id', '=', id)
        .execute();
      if (Boolean(old.monitor_enabled) !== monitorEnabled) {
        await tx.deleteFrom('service_monitor_observations').where('location_id', '=', id).execute();
        if (monitorEnabled)
          await tx
            .insertInto('service_monitor_observations')
            .values(pendingObservationRow(id, now))
            .execute();
      }
      if (reset) await tx.deleteFrom('service_log_streams').where('source_id', '=', id).execute();
    } else {
      await insertMonitorLocation(tx, monitor, id, location, selectorJson, now);
    }
    normalized.push({ id, serverId, type, selector, logsEnabled, monitorEnabled, alertsEnabled });
  }
  const retired = previous.filter(
    (row) =>
      row.removed_at === null && !kept.has(locationKey(row.server_id, row.type, row.selector_json)),
  );
  if (retired.length) {
    await tx
      .updateTable('service_log_sources')
      .set({
        enabled: 0,
        monitor_enabled: 0,
        alerts_enabled: 0,
        lease: null,
        lease_until: 0,
        removed_at: now,
      })
      .where(
        'id',
        'in',
        retired.map((row) => row.id),
      )
      .execute();
    await tx
      .deleteFrom('service_monitor_observations')
      .where(
        'location_id',
        'in',
        retired.map((row) => row.id),
      )
      .execute();
  }
  // Recreating a previously deleted project monitor explicitly opts these hosts back in.
  const optedIn = [...new Set(normalized.filter((l) => l.monitorEnabled).map((l) => l.serverId))];
  if (monitor.service_id && optedIn.length)
    await tx
      .updateTable('service_runtime_discovery')
      .set({ suppressed: 0 })
      .where('service_id', '=', monitor.service_id)
      .where('server_id', 'in', optedIn)
      .where('suppressed', '=', 1)
      .execute();
  return normalized;
}

export async function syncServiceLogSources(
  tx: Transaction<Database>,
  projectId: string,
  serviceId: string,
  config: ServiceLogConfig,
) {
  if (!config.locations && config.enabled && !config.serverIds.length)
    throw new BadRequestException('开启日志收集时至少选择一台服务器');
  const service = await tx
    .selectFrom('services')
    .select(['name', 'runtime_name'])
    .where('id', '=', serviceId)
    .where('project_id', '=', projectId)
    .executeTakeFirstOrThrow();
  const locations = configuredLocations(config);
  if (
    !locations.length &&
    !(await tx
      .selectFrom('service_monitors')
      .select('id')
      .where('id', '=', serviceId)
      .executeTakeFirst())
  )
    return collectionSettings([]);
  const monitor = await tx
    .insertInto('service_monitors')
    .values({
      id: serviceId,
      name: service.name,
      service_id: serviceId,
      project_id: projectId,
      runtime_name: service.runtime_name,
      revision: 1,
    })
    .onConflict((c) =>
      c.column('id').doUpdateSet((eb) => ({ revision: eb('service_monitors.revision', '+', 1) })),
    )
    .returningAll()
    .executeTakeFirstOrThrow();
  return collectionSettings(await replaceMonitorLocations(tx, monitor, locations));
}
