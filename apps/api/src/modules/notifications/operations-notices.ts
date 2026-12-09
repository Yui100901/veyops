import type { Kysely } from 'kysely';
import type { Database } from '../../core/database/schema';
import type { NotificationsQuery } from './notification.types';
export function operationsInbox(db: Kysely<Database>, user: string) {
  return db
    .selectFrom('operations_notices as n')
    .leftJoin('projects as p', 'p.id', 'n.project_id')
    .where('n.user_id', '=', user)
    .where('p.deleted_at', 'is', null);
}
export async function operationsNotices(
  db: Kysely<Database>,
  user: string,
  filters: NotificationsQuery,
) {
  const rows = await operationsInbox(db, user)
    .select([
      'n.id',
      'n.title',
      'n.message',
      'n.href',
      'n.level',
      'n.created_at as createdAt',
      'n.read_at as readAt',
      'n.project_id as projectId',
      'p.name as projectName',
    ])
    .$if(!!filters.projectId, (q) => q.where('n.project_id', '=', filters.projectId!))
    .$if(!!filters.level, (q) => q.where('n.level', '=', filters.level!))
    .$if(filters.unread !== undefined, (q) =>
      q.where('n.read_at', filters.unread === 'true' ? 'is' : 'is not', null),
    )
    .orderBy('n.created_at', 'desc')
    .orderBy('n.id', 'desc')
    .limit(200)
    .execute();
  return rows.map((r) => ({
    ...r,
    stage: 'OPERATIONS' as const,
    status: '',
    mailStatus: null,
    taskId: null,
    environmentName: null,
    serviceName: null,
  }));
}
