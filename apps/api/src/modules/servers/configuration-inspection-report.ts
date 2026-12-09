import type { ConfigurationFacts, ConfigurationField } from './configuration-comparison';
import type { ConfigurationSample } from './configuration-collector.service';

export interface ConfigurationBaseline {
  groupId: string;
  groupName: string;
  version: number;
  fields: ConfigurationField[];
  values: ConfigurationFacts;
  referenceServerId: string;
  referenceServerName: string;
  reportId: string;
  confirmedAt: number;
  intervalMinutes: number | null;
}

export interface PriorReadings {
  lastSuccessfulAt: number | null;
  facts: ConfigurationFacts;
  driftSince: Partial<Record<ConfigurationField, number>>;
}

type FieldStatus = 'EQUAL' | 'DIFFERENT' | 'UNKNOWN';
type HostStatus = 'DRIFT' | 'MATCH' | 'UNKNOWN';

export function compareSample(
  sample: ConfigurationSample,
  tracked: ConfigurationField[],
  expected: ConfigurationFacts,
  prior: PriorReadings,
) {
  const fields = tracked.map((key) => {
    const actual = sample.facts[key] ?? null;
    const wanted = expected[key] ?? null;
    const last = prior.facts[key] ?? null;
    const status: FieldStatus =
      actual === null || wanted === null ? 'UNKNOWN' : actual === wanted ? 'EQUAL' : 'DIFFERENT';
    return {
      key,
      expected: wanted,
      actual,
      previous: last,
      status,
      changed: actual !== null && last !== null && actual !== last,
      firstDifferentAt: status === 'DIFFERENT' ? (prior.driftSince[key] ?? sample.sampledAt) : null,
    };
  });
  const status: HostStatus = fields.some((f) => f.status === 'DIFFERENT')
    ? 'DRIFT'
    : fields.every((f) => f.status === 'EQUAL')
      ? 'MATCH'
      : 'UNKNOWN';
  const lastSuccessfulAt =
    sample.status === 'UNAVAILABLE' ? prior.lastSuccessfulAt : sample.sampledAt;
  return {
    serverId: sample.serverId,
    name: sample.serverName,
    status,
    sampleStatus: sample.status,
    sampledAt: sample.sampledAt,
    lastSuccessfulAt,
    fields,
  };
}

export interface InspectionSummary {
  id: string;
  groupId: string | null;
  groupName: string | null;
  createdAt: number;
  source: 'MANUAL' | 'SCHEDULED';
  baselineVersion: number | null;
  referenceServerId: string | null;
  referenceServerName: string | null;
  counts: Record<HostStatus, number>;
}

export interface ConfigurationReport extends InspectionSummary {
  groupVersionAtSampling: number;
  fields: ConfigurationField[];
  values: ConfigurationFacts;
  hosts: ReturnType<typeof compareSample>[];
}
