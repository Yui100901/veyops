import type { Kysely, Migration } from 'kysely';
import type { Database } from './schema';

export interface ReleaseBatch {
  id: string;
  project_id: string;
  inputs_json: string;
  created_at: number;
}
export interface BatchMember {
  run_id: string;
  batch_id: string;
  server_id: string;
  attempt: number;
  previous_id: string | null;
}

interface UpstreamSnapshot {
  trigger?: { triggerEventId?: string; parameterSources?: Record<string, unknown> };
  simplified?: {
    artifactInputs?: { parameterId?: string; source: string; artifactId?: string }[];
    release?: { artifactId?: string };
    workspaceSource?: { artifactId?: string };
  };
}

// Event membership was persisted before batches existed. Never group manual runs by time or name.
export async function restoreUpstreamReleaseBatches(db: Kysely<Database>) {
  let after = '';
  for (;;) {
    const events = await db
      .selectFrom('execution_graph_trigger_events as e')
      .innerJoin('execution_graph_triggers as t', 't.id', 'e.trigger_id')
      .leftJoin('release_batches as b', 'b.id', 'e.run_id')
      .select(['e.id', 'e.run_id', 'e.input_value', 'e.created_at', 't.project_id'])
      .where('t.kind', '=', 'UPSTREAM')
      .where('e.status', '=', 'QUEUED')
      .where('e.run_id', 'is not', null)
      .where('b.id', 'is', null)
      .where('e.id', '>', after)
      .orderBy('e.id')
      .limit(100)
      .execute();
    if (!events.length) return;
    after = events.at(-1)!.id;
    const members = await db
      .selectFrom('execution_graph_trigger_event_runs as m')
      .innerJoin('execution_flow_runs as r', 'r.id', 'm.run_id')
      .select([
        'm.event_id',
        'r.id',
        'r.project_id',
        'r.flow_id',
        'r.version',
        'r.trigger_type',
        'r.execution_server_id',
        'r.inputs_json',
      ])
      .where(
        'm.event_id',
        'in',
        events.map((e) => e.id),
      )
      .execute();
    for (const e of events) {
      const rows = members.filter((r) => r.event_id === e.id);
      const head = rows.find((r) => r.id === e.run_id);
      if (
        !head ||
        rows.length < 2 ||
        new Set(rows.map((r) => r.execution_server_id)).size !== rows.length ||
        rows.some(
          (r) =>
            !r.execution_server_id ||
            r.trigger_type !== 'UPSTREAM' ||
            r.project_id !== e.project_id ||
            r.version !== head.version ||
            r.flow_id !== head.flow_id,
        )
      )
        continue;
      const snapshot = JSON.parse(head.inputs_json) as UpstreamSnapshot;
      const event = JSON.parse(e.input_value ?? '{}') as { value?: string };
      const parameters: Record<string, string> = {};
      const keys = Object.keys(snapshot.trigger?.parameterSources ?? {});
      for (const key of keys) {
        const plan = snapshot.simplified;
        const id =
          key === 'artifactId'
            ? plan?.release?.artifactId
            : key === 'workspaceArtifactId'
              ? plan?.workspaceSource?.artifactId
              : plan?.artifactInputs?.find(
                  (a) => a.source === 'RUN_PARAMETER' && a.parameterId === key,
                )?.artifactId;
        if (id) parameters[key] = id;
      }
      // Keep readable history even when the original runtime overrides cannot be reconstructed.
      const recoverable =
        snapshot.trigger?.triggerEventId === e.id &&
        !!snapshot.trigger.parameterSources &&
        keys.length === Object.keys(parameters).length;
      const inputs = recoverable ? { value: event.value ?? undefined, parameters } : null;
      await db
        .insertInto('release_batches')
        .values({
          id: head.id,
          project_id: e.project_id,
          inputs_json: JSON.stringify(inputs),
          created_at: e.created_at,
        })
        .execute();
      await db
        .insertInto('release_batch_members')
        .values(
          rows.map((row) => ({
            batch_id: head.id,
            run_id: row.id,
            server_id: row.execution_server_id!,
            attempt: 1,
            previous_id: null,
          })),
        )
        .execute();
    }
  }
}

export const releaseBatchMigration: Migration = {
  async up(db) {
    await db.schema
      .createTable('release_batches')
      .addColumn('id', 'text', (c) => c.primaryKey())
      .addColumn('project_id', 'text', (c) =>
        c.notNull().references('projects.id').onDelete('cascade'),
      )
      .addColumn('inputs_json', 'text', (c) => c.notNull())
      .addColumn('created_at', 'bigint', (c) => c.notNull())
      .execute();
    await db.schema
      .createTable('release_batch_members')
      .addColumn('run_id', 'text', (c) =>
        c.primaryKey().references('execution_flow_runs.id').onDelete('cascade'),
      )
      .addColumn('batch_id', 'text', (c) =>
        c.notNull().references('release_batches.id').onDelete('cascade'),
      )
      .addColumn('server_id', 'text', (c) => c.notNull())
      .addColumn('attempt', 'integer', (c) => c.notNull())
      .addColumn('previous_id', 'text')
      .addUniqueConstraint('release_batch_member_attempt', ['batch_id', 'server_id', 'attempt'])
      .execute();
    await restoreUpstreamReleaseBatches(db);
  },
  async down(db) {
    await db.schema.dropTable('release_batch_members').execute();
    await db.schema.dropTable('release_batches').execute();
  },
};
