import type { SshTarget } from '../../infrastructure/ssh/ssh.service';

export interface ProbeJob {
  addressId: string;
  revision: number;
  lease: string;
  url: string;
  serverId: string | null;
  target: SshTarget | null;
}

export interface ProbeObservation {
  status: 'UP' | 'DOWN' | 'UNKNOWN';
  category: 'OK' | 'HTTP' | 'TLS' | 'NETWORK' | 'TIMEOUT' | 'LOCATION' | 'POLICY';
  httpStatus: number | null;
  latencyMs: number | null;
  certExpiresAt: number | null;
}

export interface AddressProbeSummary {
  status: ProbeObservation['status'] | 'PENDING';
  category: ProbeObservation['category'] | null;
  httpStatus: number | null;
  latencyMs: number | null;
  certExpiresAt: number | null;
  checkedAt: number | null;
  lastSuccessAt: number | null;
  failureSince: number | null;
  revision: number;
  url: string;
  serverId: string | null;
  locationName: string;
  certificateWarningDays: number;
}

export function displayedProbe(
  url: string,
  revision: number,
  serverId: string | null,
  locationName: string | null,
  certificateWarningDays: number,
  currentJson: string | null,
): AddressProbeSummary {
  const destination = {
    url,
    revision,
    serverId,
    locationName: serverId ? (locationName ?? '已停用的探测位置') : '管理端',
    certificateWarningDays,
  };
  const prior = currentJson ? (JSON.parse(currentJson) as AddressProbeSummary) : undefined;
  if (prior?.revision === revision && prior.url === url && prior.serverId === serverId)
    return { ...prior, ...destination };
  return {
    ...destination,
    status: 'PENDING',
    category: null,
    httpStatus: null,
    latencyMs: null,
    certExpiresAt: null,
    checkedAt: null,
    lastSuccessAt: null,
    failureSince: null,
  };
}
