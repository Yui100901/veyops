import { isIP } from 'node:net';

export const phases = ['DNS', 'TCP', 'TLS', 'HTTP'] as const;
export type Phase = (typeof phases)[number];
export interface DiagnosticTrace {
  addresses: string[];
  connectedIp: string | null;
  stage: Phase | null;
  durations: Partial<Record<Phase, number>>;
}

export function newTrace(): DiagnosticTrace {
  return { addresses: [], connectedIp: null, stage: null, durations: {} };
}

export function remoteTrace(value: unknown): DiagnosticTrace | undefined {
  if (!value || typeof value !== 'object') return;
  const row = value as DiagnosticTrace;
  if (
    !Array.isArray(row.addresses) ||
    row.addresses.length > 16 ||
    !row.addresses.every((ip) => typeof ip === 'string' && isIP(ip)) ||
    !(row.connectedIp === null || (typeof row.connectedIp === 'string' && isIP(row.connectedIp))) ||
    !(row.stage === null || phases.includes(row.stage)) ||
    !row.durations
  )
    return;
  const result = newTrace();
  result.addresses = row.addresses;
  result.connectedIp = row.connectedIp;
  result.stage = row.stage;
  for (const phase of phases) {
    const ms = row.durations[phase];
    if (ms === undefined) continue;
    if (!Number.isInteger(ms) || ms < 0 || ms > 60000) return;
    result.durations[phase] = ms;
  }
  return result;
}
