import { PostgresAdapter, sql, type Kysely, type Migration } from 'kysely';

export function releaseServiceField<DB>(db: Kysely<DB>, name: 'inputs_json' | 'r.inputs_json') {
  const column = sql.ref(name);
  return db.getExecutor().adapter instanceof PostgresAdapter
    ? sql<string>`cast(${column} as jsonb) #>> '{simplified,serviceId}'`
    : sql<string>`cast(json_extract(${column}, '$.simplified.serviceId') as text)`;
}

// '0' represents a platform run; the prefix keeps it distinct from any historical host ID.
export function releaseHostKey(name: 'execution_server_id' | 'r.execution_server_id') {
  return sql<string>`cast(coalesce('1' || ${sql.ref(name)}, '0') as text)`;
}

export const flowCatalogIndexes: Migration = {
  async up(db) {
    await sql`create index execution_flow_runs_catalog_latest
      on execution_flow_runs(project_id, flow_id, created_at desc, id desc)
      where deleted_at is null and parent_run_id is null`.execute(db);
    const service = releaseServiceField(db, 'inputs_json');
    await sql`create index execution_flow_runs_service_host_latest
      on execution_flow_runs(project_id, (${service}), (${releaseHostKey('execution_server_id')}), created_at desc, id desc)
      where deleted_at is null and (${service}) is not null`.execute(db);
  },
  async down(db) {
    await db.schema.dropIndex('execution_flow_runs_service_host_latest').execute();
    await db.schema.dropIndex('execution_flow_runs_catalog_latest').execute();
  },
};
