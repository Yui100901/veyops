export type AddressProbeStatus = 'PENDING' | 'UP' | 'DOWN' | 'UNKNOWN';
export type AddressProbeCategory =
  'OK' | 'HTTP' | 'TLS' | 'NETWORK' | 'TIMEOUT' | 'LOCATION' | 'POLICY';

export interface AddressProbeSummary {
  status: AddressProbeStatus;
  category: AddressProbeCategory | null;
  url: string;
  serverId: string | null;
  locationName: string;
  revision: number;
  checkedAt: number | null;
  lastSuccessAt: number | null;
  failureSince: number | null;
  httpStatus: number | null;
  latencyMs: number | null;
  certExpiresAt: number | null;
  certificateWarningDays: number;
}

export interface AddressProbeConfig {
  addressId: string;
  enabled: boolean;
  revision: number;
  serverId: string | null;
  locationName: string;
  url: string;
  intervalSeconds: number;
  failureThreshold: number;
  certificateWarningDays: number;
  summary: AddressProbeSummary | null;
}

export const probeStatusNames: Record<AddressProbeStatus, string> = {
  PENDING: '待检查',
  UP: '可用',
  DOWN: '异常',
  UNKNOWN: '未知',
};

export const probeCategories: Record<AddressProbeCategory, string> = {
  OK: '访问成功',
  HTTP: 'HTTP 响应异常',
  TLS: '证书或 TLS 校验失败',
  NETWORK: '目标网络连接失败',
  TIMEOUT: '访问超时',
  LOCATION: '探测位置不可用',
  POLICY: '探测策略限制',
};

export function certificateDays(sample: AddressProbeSummary) {
  if (!sample.url.toLowerCase().startsWith('https:') || sample.certExpiresAt === null) return null;
  return Math.ceil((sample.certExpiresAt - (sample.checkedAt ?? Date.now())) / 86_400_000);
}

export function probeCaption(sample: AddressProbeSummary) {
  const days = certificateDays(sample);
  const status = probeStatusNames[sample.status];
  if (days === null || days > sample.certificateWarningDays) return status;
  return days <= 0 ? status + ' · 证书已到期' : status + ' · 证书剩 ' + days + ' 天';
}
