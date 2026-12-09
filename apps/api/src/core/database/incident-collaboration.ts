import type { Migration } from 'kysely';

export interface IncidentTables {
  incident_cases: {
    id: string;
    anchor_id: string;
    owner_id: string | null;
    revision: number;
    reviewed_at: number | null;
    latest_note: string;
    latest_task: string | null;
  };
  incident_history: {
    id: string;
    case_id: string;
    revision: number;
    action: string;
    actor: string;
    previous_owner: string | null;
    next_owner: string | null;
    note: string;
    task_id: string | null;
    at: number;
  };
  operations_notices: {
    id: string;
    user_id: string;
    event_key: string;
    project_id: string | null;
    title: string;
    message: string;
    href: string;
    level: string;
    created_at: number;
    read_at: number | null;
  };
}
export const incidentCollaboration: Migration = {
  async up(db) {
    await db.schema
      .createTable('incident_cases')
      .addColumn('id', 'text', (c) => c.primaryKey())
      .addColumn('anchor_id', 'text', (c) =>
        c.notNull().unique().references('service_monitor_events.id').onDelete('cascade'),
      )
      .addColumn('owner_id', 'text')
      .addColumn('revision', 'integer', (c) => c.notNull())
      .addColumn('reviewed_at', 'bigint')
      .addColumn('latest_note', 'text', (c) => c.notNull())
      .addColumn('latest_task', 'text')
      .execute();
    await db.schema
      .createTable('incident_history')
      .addColumn('id', 'text', (c) => c.primaryKey())
      .addColumn('case_id', 'text', (c) =>
        c.notNull().references('incident_cases.id').onDelete('cascade'),
      )
      .addColumn('revision', 'integer', (c) => c.notNull())
      .addColumn('action', 'text', (c) => c.notNull())
      .addColumn('actor', 'text', (c) => c.notNull())
      .addColumn('previous_owner', 'text')
      .addColumn('next_owner', 'text')
      .addColumn('note', 'text', (c) => c.notNull())
      .addColumn('task_id', 'text')
      .addColumn('at', 'bigint', (c) => c.notNull())
      .addUniqueConstraint('incident_case_revision', ['case_id', 'revision'])
      .execute();
    await db.schema
      .createIndex('incident_task_history')
      .on('incident_history')
      .column('task_id')
      .execute();
    await db.schema
      .createTable('operations_notices')
      .addColumn('id', 'text', (c) => c.primaryKey())
      .addColumn('user_id', 'text', (c) => c.notNull().references('users.id').onDelete('cascade'))
      .addColumn('event_key', 'text', (c) => c.notNull())
      .addColumn('project_id', 'text')
      .addColumn('title', 'text', (c) => c.notNull())
      .addColumn('message', 'text', (c) => c.notNull())
      .addColumn('href', 'text', (c) => c.notNull())
      .addColumn('level', 'text', (c) => c.notNull())
      .addColumn('created_at', 'bigint', (c) => c.notNull())
      .addColumn('read_at', 'bigint')
      .addUniqueConstraint('operations_notice_recipient', ['event_key', 'user_id'])
      .execute();
    await db.schema
      .createIndex('operations_notice_inbox')
      .on('operations_notices')
      .columns(['user_id', 'read_at', 'created_at'])
      .execute();
  },
  async down(db) {
    for (const name of ['operations_notices', 'incident_history', 'incident_cases'])
      await db.schema.dropTable(name).execute();
  },
};
