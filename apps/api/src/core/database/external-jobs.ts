import type { Migration } from 'kysely';
export interface ExternalJobTables {
  external_jobs: {
    id: string;
    service_id: string;
    name: string;
    cron: string;
    zone: string;
    grace: number;
    digest: string | null;
    enabled: number;
    next_due: number;
    wake_at: number;
    last_received: number | null;
    last_success: number | null;
  };
  external_cycles: {
    job_id: string;
    due: number;
    deadline: number;
    state: string;
    abnormal_at: number | null;
    recovered_at: number | null;
  };
  external_receipts: {
    id: string;
    job_id: string;
    run_key: string | null;
    planned: number | null;
    due: number | null;
    result: string;
    summary: string;
    received: number;
  };
  external_subscriptions: { job_id: string; user_id: string };
}
export const externalJobs: Migration = {
  async up(db) {
    await db.schema
      .createTable('external_jobs')
      .addColumn('id', 'text', (c) => c.primaryKey())
      .addColumn('service_id', 'text', (c) =>
        c.notNull().references('services.id').onDelete('cascade'),
      )
      .addColumn('name', 'text', (c) => c.notNull())
      .addColumn('cron', 'text', (c) => c.notNull())
      .addColumn('zone', 'text', (c) => c.notNull())
      .addColumn('grace', 'integer', (c) => c.notNull())
      .addColumn('digest', 'text')
      .addColumn('enabled', 'integer', (c) => c.notNull())
      .addColumn('next_due', 'bigint', (c) => c.notNull())
      .addColumn('wake_at', 'bigint', (c) => c.notNull())
      .addColumn('last_received', 'bigint')
      .addColumn('last_success', 'bigint')
      .execute();
    await db.schema
      .createIndex('external_jobs_wake')
      .on('external_jobs')
      .columns(['enabled', 'wake_at'])
      .execute();
    await db.schema
      .createIndex('external_jobs_service')
      .on('external_jobs')
      .column('service_id')
      .execute();
    await db.schema
      .createTable('external_cycles')
      .addColumn('job_id', 'text', (c) =>
        c.notNull().references('external_jobs.id').onDelete('cascade'),
      )
      .addColumn('due', 'bigint', (c) => c.notNull())
      .addColumn('deadline', 'bigint', (c) => c.notNull())
      .addColumn('state', 'text', (c) => c.notNull())
      .addColumn('abnormal_at', 'bigint')
      .addColumn('recovered_at', 'bigint')
      .addPrimaryKeyConstraint('external_cycle_identity', ['job_id', 'due'])
      .execute();
    await db.schema
      .createIndex('external_cycle_deadline')
      .on('external_cycles')
      .columns(['job_id', 'state', 'deadline'])
      .execute();
    await db.schema
      .createTable('external_receipts')
      .addColumn('id', 'text', (c) => c.primaryKey())
      .addColumn('job_id', 'text', (c) =>
        c.notNull().references('external_jobs.id').onDelete('cascade'),
      )
      .addColumn('run_key', 'text')
      .addColumn('planned', 'bigint')
      .addColumn('due', 'bigint')
      .addColumn('result', 'text', (c) => c.notNull())
      .addColumn('summary', 'text', (c) => c.notNull())
      .addColumn('received', 'bigint', (c) => c.notNull())
      .addUniqueConstraint('external_run_identity', ['job_id', 'run_key'])
      .execute();
    await db.schema
      .createIndex('external_receipt_time')
      .on('external_receipts')
      .columns(['job_id', 'received'])
      .execute();
    await db.schema
      .createTable('external_subscriptions')
      .addColumn('job_id', 'text', (c) =>
        c.notNull().references('external_jobs.id').onDelete('cascade'),
      )
      .addColumn('user_id', 'text', (c) => c.notNull().references('users.id').onDelete('cascade'))
      .addPrimaryKeyConstraint('external_subscriber', ['job_id', 'user_id'])
      .execute();
  },
  async down(db) {
    for (const n of [
      'external_subscriptions',
      'external_receipts',
      'external_cycles',
      'external_jobs',
    ])
      await db.schema.dropTable(n).execute();
  },
};
