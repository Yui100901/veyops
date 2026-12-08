import type { Kysely } from 'kysely';
import type { Database } from '../../core/database/schema';
import { monitorLocations } from './monitor-activity';

interface SampleTiming {
  dueAt: number | null;
  leaseUntil: number | null;
  sampledAt: number | null;
}

function summarize(timings: SampleTiming[], now: number) {
  const ages: number[] = [];
  let dueCount = 0;
  let dueWithoutTimestamp = 0;
  let oldestDueAgeMs: number | null = null;
  let latestSampleAt: number | null = null;
  for (const { dueAt, leaseUntil, sampledAt } of timings) {
    if ((dueAt ?? 0) <= now && (leaseUntil ?? 0) <= now) {
      dueCount++;
      // Older pending records use zero (or no observation row) for "immediately due".
      if (!dueAt) dueWithoutTimestamp++;
      else oldestDueAgeMs = Math.max(oldestDueAgeMs ?? 0, now - dueAt);
    }
    if (sampledAt !== null) {
      latestSampleAt = Math.max(latestSampleAt ?? 0, sampledAt);
      ages.push(Math.max(0, now - sampledAt));
    }
  }
  ages.sort((a, b) => a - b);
  return {
    sources: timings.length,
    dueCount,
    dueWithoutTimestamp,
    oldestDueAgeMs,
    unsampledCount: timings.length - ages.length,
    latestSampleAt,
    ageP50Ms: ages[Math.ceil(ages.length * 0.5) - 1] ?? null,
    ageP95Ms: ages[Math.ceil(ages.length * 0.95) - 1] ?? null,
  };
}

export async function samplingQueueMetrics(db: Kysely<Database>, now = Date.now()) {
  const locations = await monitorLocations(db)
    .leftJoin('service_monitor_observations as o', 'o.location_id', 'l.id')
    .where('h.is_active', '=', 1)
    .where('l.removed_at', 'is', null)
    .where((eb) => eb.or([eb('l.enabled', '=', 1), eb('l.monitor_enabled', '=', 1)]))
    .select([
      'l.monitor_enabled',
      'o.next_at as stateDue',
      'o.lease_until as stateLease',
      'o.checked_at as stateAt',
      'l.enabled',
      'l.next_at as logDue',
      'l.lease_until as logLease',
      'l.succeeded_at as logAt',
    ])
    .execute();
  const states: SampleTiming[] = [];
  const logs: SampleTiming[] = [];
  for (const location of locations) {
    if (location.monitor_enabled)
      states.push({
        dueAt: location.stateDue,
        leaseUntil: location.stateLease,
        sampledAt: location.stateAt,
      });
    if (location.enabled)
      logs.push({
        dueAt: location.logDue,
        leaseUntil: location.logLease,
        sampledAt: location.logAt,
      });
  }
  return { asOf: now, state: summarize(states, now), logs: summarize(logs, now) };
}
