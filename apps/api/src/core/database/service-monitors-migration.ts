import { sql, type Kysely, type Migration } from 'kysely';
import type { Database } from './schema';
import type { ServiceLogConfig } from '../../modules/service-logs/service-log-config';
import { serviceLogsMigration } from './service-log-migration';

export const serviceMonitorsMigration: Migration = {
  async up(db) {
    await sql`create table service_monitors (
      id text primary key, name text not null, revision integer not null,
      project_id text references projects(id) on delete cascade,
      service_id text unique references services(id) on delete cascade, runtime_name text,
      check ((project_id is null and service_id is null) or (project_id is not null and service_id is not null))
    )`.execute(db);
    await sql`insert into service_monitors (id,name,revision,project_id,service_id,runtime_name)
      select s.id,s.name,1,s.project_id,s.id,s.runtime_name from services s
      where exists (select 1 from service_log_sources x where x.service_id=s.id)`.execute(db);
    // SQLite cannot relax the existing NOT NULL foreign keys in-place. Rebuild
    // the three related tables together and preserve every source, entry and cursor ID.
    await sql`create table monitor_sources_next (
      id text primary key, monitor_id text not null references service_monitors(id) on delete cascade,
      project_id text references projects(id) on delete cascade, service_id text references services(id) on delete cascade,
      server_id text not null references servers(id) on delete cascade, type text not null, selector_json text not null,
      enabled integer not null, monitor_enabled integer not null, alerts_enabled integer not null, removed_at bigint,
      read_from bigint not null, next_at bigint not null, lease text, lease_until bigint not null,
      attempted_at bigint, succeeded_at bigint, error text,
      unique(monitor_id,server_id,type,selector_json)
    )`.execute(db);
    await sql`insert into monitor_sources_next
      (id,monitor_id,project_id,service_id,server_id,type,selector_json,enabled,monitor_enabled,alerts_enabled,
       removed_at,read_from,next_at,lease,lease_until,attempted_at,succeeded_at,error)
      select id,service_id,project_id,service_id,server_id,type,'{"kind":"RUNTIME_NAME"}',
        enabled,enabled,enabled,null,read_from,next_at,null,0,attempted_at,succeeded_at,error from service_log_sources`.execute(
      db,
    );
    await sql`create table monitor_streams_next (
      source_id text not null references monitor_sources_next(id) on delete cascade, instance_id text not null,
      cursor text not null, updated_at bigint not null, primary key(source_id,instance_id)
    )`.execute(db);
    await sql`create table monitor_entries_next (
      id text primary key, source_id text not null references monitor_sources_next(id) on delete cascade,
      instance_id text not null, instance_name text not null, at bigint not null, stream text not null, message text not null
    )`.execute(db);
    await sql`insert into monitor_streams_next select source_id,instance_id,cursor,updated_at from service_log_streams`.execute(
      db,
    );
    await sql`insert into monitor_entries_next select id,source_id,instance_id,instance_name,at,stream,message from service_log_entries`.execute(
      db,
    );
    for (const table of ['service_log_entries', 'service_log_streams', 'service_log_sources'])
      await db.schema.dropTable(table).execute();
    for (const [from, to] of [
      ['monitor_sources_next', 'service_log_sources'],
      ['monitor_streams_next', 'service_log_streams'],
      ['monitor_entries_next', 'service_log_entries'],
    ] as const)
      await db.schema.alterTable(from).renameTo(to).execute();
    await db.schema
      .createIndex('service_log_due')
      .on('service_log_sources')
      .columns(['enabled', 'next_at'])
      .execute();
    await db.schema
      .createIndex('service_log_entries_source_time')
      .on('service_log_entries')
      .columns(['source_id', 'at', 'id'])
      .execute();
    await db.schema
      .createIndex('service_log_entries_time')
      .on('service_log_entries')
      .column('at')
      .execute();
    const database = db as Kysely<Database>;
    const services = await database
      .selectFrom('services as s')
      .innerJoin('service_monitors as m', 'm.service_id', 's.id')
      .select(['s.id', 's.log_settings_json'])
      .execute();
    const now = Date.now();
    for (const service of services) {
      const old = JSON.parse(service.log_settings_json) as ServiceLogConfig;
      const sources = await database
        .selectFrom('service_log_sources')
        .selectAll()
        .where('monitor_id', '=', service.id)
        .execute();
      const selected = sources.filter(
        (s) => s.enabled || (s.type === old.mode && old.serverIds.includes(s.server_id)),
      );
      const retired = sources.filter((s) => !selected.includes(s));
      if (retired.length)
        await database
          .updateTable('service_log_sources')
          .set({ removed_at: now })
          .where(
            'id',
            'in',
            retired.map((s) => s.id),
          )
          .execute();
      const locations = selected.map((s) => ({
        id: s.id,
        serverId: s.server_id,
        type: s.type,
        selector: { kind: 'RUNTIME_NAME' as const },
        logsEnabled: Boolean(s.enabled),
        monitorEnabled: Boolean(s.enabled),
        alertsEnabled: Boolean(s.enabled),
      }));
      await database
        .updateTable('services')
        .set({ log_settings_json: JSON.stringify({ ...old, locations }) })
        .where('id', '=', service.id)
        .execute();
    }
  },
  async down(db) {
    const database = db as Kysely<Database>;
    const independent = await database
      .selectFrom('service_monitors')
      .select('id')
      .where('service_id', 'is', null)
      .limit(1)
      .executeTakeFirst();
    const custom = await database
      .selectFrom('service_log_sources')
      .select('id')
      .where('selector_json', '!=', '{"kind":"RUNTIME_NAME"}')
      .limit(1)
      .executeTakeFirst();
    if (independent || custom) throw new Error('旧版无法保留独立监控或自定义部署位置');
    const services = await database
      .selectFrom('services as s')
      .innerJoin('service_monitors as m', 'm.service_id', 's.id')
      .select(['s.id', 's.log_settings_json'])
      .execute();
    for (const service of services) {
      const { locations, ...legacy } = JSON.parse(service.log_settings_json) as ServiceLogConfig;
      if (
        locations?.some(
          (l) =>
            l.type !== legacy.mode ||
            l.logsEnabled !== legacy.enabled ||
            l.monitorEnabled !== l.logsEnabled ||
            l.alertsEnabled !== l.logsEnabled,
        )
      )
        throw new Error('旧版无法保留逐部署位置的采集设置');
      await database
        .updateTable('services')
        .set({ log_settings_json: JSON.stringify(legacy) })
        .where('id', '=', service.id)
        .execute();
    }
    await sql`create temporary table previous_log_sources as select id,project_id,service_id,server_id,type,enabled,read_from,next_at,lease,lease_until,attempted_at,succeeded_at,error from service_log_sources`.execute(
      db,
    );
    await sql`create temporary table previous_log_streams as select * from service_log_streams`.execute(
      db,
    );
    await sql`create temporary table previous_log_entries as select * from service_log_entries`.execute(
      db,
    );
    await serviceLogsMigration.down!(db);
    await db.schema.dropTable('service_monitors').execute();
    await serviceLogsMigration.up(db);
    for (const suffix of ['sources', 'streams', 'entries']) {
      const snapshot = 'previous_log_' + suffix;
      await sql`insert into ${sql.table('service_log_' + suffix)} select * from ${sql.table(snapshot)}`.execute(
        db,
      );
      await db.schema.dropTable(snapshot).execute();
    }
  },
};
