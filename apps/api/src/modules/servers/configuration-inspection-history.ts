import { sql, type Transaction } from 'kysely';
import type { Database } from '../../core/database/schema';
import type {
  ConfigurationFacts,
  ConfigurationField,
  ConfigurationSample,
} from './configuration-comparison';
import {
  compareSample,
  type PriorReadings,
  type ConfigurationReport,
} from './configuration-inspection-report';

// A reserved field outside the fixed Linux probe fields records when any sample succeeded.
const successTime = '';
type PreviousField = {
  server_id: string;
  field: ConfigurationField | '';
  previous: string | null;
  first_drift: number | null;
};

export async function recordConfigurationSamples(
  tx: Transaction<Database>,
  scope: string,
  reference: string,
  fields: ConfigurationField[],
  values: ConfigurationFacts,
  samples: ConfigurationSample[],
) {
  const hosts: ConfigurationReport['hosts'] = [];
  const counts = { MATCH: 0, DRIFT: 0, UNKNOWN: 0 };
  if (!samples.length) return { hosts, counts };
  // Probe one bounded set of indexed predecessors. A delayed inspection must still see
  // earlier samples, and the same shared observation can never be its own predecessor.
  const inputs = sql.join(
    samples.map((s) => sql`(cast(${s.serverId} as text), cast(${s.sampledAt} as bigint))`),
  );
  const keys = sql.join([...fields, successTime].map((key) => sql`(cast(${key} as text))`));
  const { rows } = await sql<PreviousField>`
    with hosts(server_id, at) as (values ${inputs}), fields(field) as (values ${keys})
    select h.server_id, f.field, coalesce(
      (select r.value from configuration_host_readings r where r.scope_id = ${scope}
        and r.server_id = h.server_id and r.field = f.field and r.sampled_at < h.at
        order by r.sampled_at desc limit 1),
      (select r.value from configuration_host_readings r where r.server_id = h.server_id
        and r.field = f.field and r.sampled_at < h.at order by r.sampled_at desc limit 1)
    ) as previous,
      (select d.sampled_at from configuration_field_comparisons d where d.scope_id = ${scope}
        and d.server_id = h.server_id and d.reference_key = ${reference} and d.field = f.field
        and d.matches = 0 and d.sampled_at < h.at and d.sampled_at > coalesce(
          (select e.sampled_at from configuration_field_comparisons e where e.scope_id = ${scope}
            and e.server_id = h.server_id and e.reference_key = ${reference} and e.field = f.field
            and e.matches = 1 and e.sampled_at < h.at order by e.sampled_at desc limit 1), -1)
        order by d.sampled_at limit 1) as first_drift
    from hosts h cross join fields f
  `.execute(tx);
  const byId = new Map<string, PriorReadings>(
    samples.map((s) => [s.serverId, { facts: {}, driftSince: {}, lastSuccessfulAt: null }]),
  );
  for (const row of rows) {
    const prior = byId.get(row.server_id)!;
    if (row.field === successTime) {
      if (row.previous !== null) prior.lastSuccessfulAt = Number(row.previous);
    } else {
      if (row.previous !== null) prior.facts[row.field] = row.previous;
      if (row.first_drift !== null) prior.driftSince[row.field] = Number(row.first_drift);
    }
  }
  const readings: Database['configuration_host_readings'][] = [];
  const comparisons: Database['configuration_field_comparisons'][] = [];
  for (const sample of samples) {
    const host = compareSample(sample, fields, values, byId.get(sample.serverId)!);
    counts[host.status]++;
    hosts.push(host);
    const identity = { scope_id: scope, server_id: sample.serverId, sampled_at: sample.sampledAt };
    if (sample.status !== 'UNAVAILABLE') {
      readings.push({ ...identity, field: successTime, value: String(sample.sampledAt) });
      for (const [field, value] of Object.entries(sample.facts))
        readings.push({ ...identity, field, value });
    }
    for (const row of host.fields)
      if (row.status !== 'UNKNOWN')
        comparisons.push({
          ...identity,
          reference_key: reference,
          field: row.key,
          matches: row.status === 'EQUAL' ? 1 : 0,
        });
  }
  // Buffer fewer than 999 parameters per statement on SQLite; repeated use of the
  // same physical sample deliberately records the reading/comparison just once.
  for (let i = 0; i < readings.length; i += 150)
    await tx
      .insertInto('configuration_host_readings')
      .values(readings.slice(i, i + 150))
      .onConflict((c) => c.doNothing())
      .execute();
  for (let i = 0; i < comparisons.length; i += 150)
    await tx
      .insertInto('configuration_field_comparisons')
      .values(comparisons.slice(i, i + 150))
      .onConflict((c) => c.doNothing())
      .execute();
  return { hosts, counts };
}
