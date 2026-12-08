import type { MonitorRow } from './monitoring-data';

export type CapacityPolicy = { usedPercent: number; consecutiveSamples: number };
export interface MountReading {
  mount: string;
  source: string | null;
  readOnly: boolean;
  totalBytes: number;
  availableBytes: number;
  usedBytes: number;
  usedPercent: number;
  sampledAt: number;
  status: 'OK' | 'LOW' | 'UNKNOWN' | 'READ_ONLY';
  growthBytes: number | null;
  growthSince: number | null;
  exhaustionAt: number | null;
  forecastReason:
    'ESTIMATED' | 'INSUFFICIENT' | 'NOT_GROWING' | 'DISCONTINUITY' | 'STALE' | 'READ_ONLY';
}
export interface CapacityDetail {
  serverId: string;
  status: MonitorRow['status'];
  sampledAt: number | null;
  policy: CapacityPolicy;
  mounts: MountReading[];
}
export interface AttributionReport {
  serverId: string;
  mount: string;
  status: 'COMPLETE' | 'PARTIAL';
  sampledAt: number;
  observedAt: number;
  usedBytes: number | null;
  attributedBytes: number;
  unattributedBytes: number | null;
  verifiedReclaimableBytes: number | null;
  notes: string[];
  items: {
    kind: 'WORKSPACE' | 'ARTIFACT' | 'IMAGE' | 'SHARED_IMAGE_LAYER';
    label: string;
    path: string | null;
    bytes: number | null;
    reclaimableBytes: number | null;
    links: { label: string; href: string }[];
  }[];
  docker: {
    images: { imageId: string; tags: string[]; logicalBytes: number | null; href: string }[];
    sharedBytes: number | null;
  };
}
