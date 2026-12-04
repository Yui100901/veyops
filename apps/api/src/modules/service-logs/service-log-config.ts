import { randomUUID } from 'node:crypto';
import type { Transaction } from 'kysely';
import type { Database } from '../../core/database/schema';

export type ServiceLogType = 'DOCKER' | 'SYSTEMD';
export interface ServiceLogConfig {
  enabled: boolean;
  mode: ServiceLogType;
  serverIds: string[];
}

export async function syncServiceLogSources(
  tx: Transaction<Database>,
  projectId: string,
  serviceId: string,
  config: ServiceLogConfig,
) {
  const now = Date.now();
  const previous = await tx
    .selectFrom('service_log_sources')
    .selectAll()
    .where('service_id', '=', serviceId)
    .execute();
  const selected = new Set(config.serverIds);
  for (const source of previous) {
    const included = source.type === config.mode && selected.delete(source.server_id);
    const enabled = Boolean(included && config.enabled);
    if (enabled === Boolean(source.enabled)) continue;
    await tx
      .updateTable('service_log_sources')
      .set({
        enabled: Number(enabled),
        lease: null,
        lease_until: 0,
        next_at: now,
        error: null,
        ...(enabled && { read_from: now, attempted_at: null, succeeded_at: null }),
      })
      .where('id', '=', source.id)
      .execute();
    if (enabled)
      await tx.deleteFrom('service_log_streams').where('source_id', '=', source.id).execute();
  }
  if (selected.size)
    await tx
      .insertInto('service_log_sources')
      .values(
        [...selected].map((serverId) => ({
          id: randomUUID(),
          project_id: projectId,
          service_id: serviceId,
          server_id: serverId,
          type: config.mode,
          enabled: Number(config.enabled),
          read_from: now - 300_000,
          next_at: now,
          lease: null,
          lease_until: 0,
          attempted_at: null,
          succeeded_at: null,
          error: null,
        })),
      )
      .execute();
}
