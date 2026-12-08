import type { Kysely } from 'kysely';
import type { Database } from '../../core/database/schema';

type Target = { serviceId?: string; serverId?: string };
// Both graph schedulers persist the resolved service scope and actual remote targets on the task.
export async function queueShellDiscovery(
  db: Kysely<Database>,
  projectId: string,
  taskIds: string | string[],
) {
  const ids = typeof taskIds === 'string' ? [taskIds] : taskIds;
  if (!ids.length) return;
  const targets = await db
    .selectFrom('tasks as t')
    .innerJoin('task_targets as h', 'h.task_id', 't.id')
    .select(['t.service_id', 'h.server_id'])
    .distinct()
    .where('t.id', 'in', ids)
    .where('t.project_id', '=', projectId)
    .where('t.status', '=', 'SUCCESS')
    .where('h.status', '=', 'SUCCESS')
    .execute();
  for (const target of targets) {
    if (target.service_id && target.server_id)
      await queueServiceDiscovery(db, projectId, {
        serviceId: target.service_id,
        serverId: target.server_id,
      });
  }
}

// Commit the discovery request with the deployment. SSH is handled by the worker after commit.
export async function queueServiceDiscovery(
  db: Kysely<Database>,
  projectId: string,
  { serviceId, serverId }: Target,
) {
  if (!serviceId || !serverId) return;
  const service = await db
    .selectFrom('services as s')
    .innerJoin('projects as p', 'p.id', 's.project_id')
    .innerJoin('servers as h', (join) => join.on('h.id', '=', serverId))
    .select('s.id')
    .where('s.id', '=', serviceId)
    .where('p.id', '=', projectId)
    .where('s.archived_at', 'is', null)
    .where('p.deleted_at', 'is', null)
    .where('s.runtime_name', 'is not', null)
    .where('h.is_active', '=', 1)
    .executeTakeFirst();
  if (!service) return;
  await db
    .insertInto('service_runtime_discovery')
    .values({
      service_id: serviceId,
      server_id: serverId,
      revision: 1,
      attempts: 0,
      next_at: Date.now(),
      suppressed: 0,
    })
    .onConflict((c) =>
      c
        .columns(['service_id', 'server_id'])
        .doUpdateSet((eb) => ({
          revision: eb('service_runtime_discovery.revision', '+', 1),
          attempts: 0,
          next_at: Date.now(),
          last_error: null,
        }))
        .where('service_runtime_discovery.suppressed', '=', 0),
    )
    .execute();
}

// Deleting a monitor also deletes its locations. Remember the operator's decision on those hosts.
export async function suppressServiceDiscovery(db: Kysely<Database>, serviceId: string) {
  const hosts = await db
    .selectFrom('service_log_sources')
    .select('server_id')
    .distinct()
    .where('service_id', '=', serviceId)
    .execute();
  if (hosts.length)
    await db
      .insertInto('service_runtime_discovery')
      .values(
        hosts.map(({ server_id }) => ({
          service_id: serviceId,
          server_id,
          revision: 1,
          attempts: 0,
          next_at: null,
          suppressed: 1,
        })),
      )
      .onConflict((c) => c.columns(['service_id', 'server_id']).doNothing())
      .execute();
  await db
    .updateTable('service_runtime_discovery')
    .set({ suppressed: 1, next_at: null })
    .where('service_id', '=', serviceId)
    .execute();
}
