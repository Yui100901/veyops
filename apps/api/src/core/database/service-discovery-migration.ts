import { sql, type Migration } from 'kysely';

export const serviceDiscoveryMigration: Migration = {
  async up(db) {
    await db.schema
      .createTable('service_runtime_discovery')
      .addColumn('service_id', 'text', (c) =>
        c.notNull().references('services.id').onDelete('cascade'),
      )
      .addColumn('server_id', 'text', (c) =>
        c.notNull().references('servers.id').onDelete('cascade'),
      )
      .addColumn('revision', 'integer', (c) => c.notNull())
      .addColumn('attempts', 'integer', (c) => c.notNull())
      .addColumn('next_at', 'bigint')
      .addColumn('suppressed', 'integer', (c) => c.notNull())
      .addPrimaryKeyConstraint('service_discovery_target', ['service_id', 'server_id'])
      .execute();
    await db.schema
      .createIndex('service_discovery_due')
      .on('service_runtime_discovery')
      .column('next_at')
      .execute();
    await sql`insert into service_runtime_discovery (service_id,server_id,revision,attempts,next_at,suppressed)
      select distinct matched.service_id,matched.server_id,1,0,0,0 from (
        select d.service_id,d.server_id,r.project_id from deployment_records d
        join pipeline_runs r on r.id=d.pipeline_run_id where d.status='SUCCESS'
        union all
        select t.service_id,h.server_id,r.project_id from execution_node_runs n
        join execution_flow_runs r on r.id=n.run_id
        join tasks t on t.id=n.task_id and t.project_id=r.project_id
        join task_targets h on h.task_id=t.id
        where n.node_type='SHELL' and n.status='SUCCESS' and t.status='SUCCESS'
          and r.status='SUCCESS' and h.status='SUCCESS'
      ) matched
      join services s on s.id=matched.service_id and s.project_id=matched.project_id
      join projects p on p.id=s.project_id join servers h on h.id=matched.server_id
      where h.is_active=1 and s.archived_at is null and p.deleted_at is null and s.runtime_name is not null`.execute(
      db,
    );
    // A deleted monitor has no remaining source rows to carry its previous opt-out.
    await sql`update service_runtime_discovery set suppressed=1,next_at=null
      where not exists (select 1 from service_monitors m where m.service_id=service_runtime_discovery.service_id)
      and exists (select 1 from audit_logs a where a.action='service_monitor.delete'
        and a.resource_type='service_monitor' and a.resource_id=service_runtime_discovery.service_id)`.execute(
      db,
    );
  },
  async down(db) {
    await db.schema.dropTable('service_runtime_discovery').execute();
  },
};
