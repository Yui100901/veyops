import { createHash } from 'node:crypto';
export const transferOwner = 'io.veyops.app-transfer';
export const maxFile = 1024 ** 3,
  maxPackage = 4 * 1024 ** 3;
export const objectName = /^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,125}$/;
export const imageId = /^sha256:[0-9a-f]{64}$/;
export function check(ok: unknown, message: string): asserts ok {
  if (!ok) throw new TransferError(message);
}
export class TransferError extends Error {}
export function hash(value: unknown): string {
  return createHash('sha256')
    .update(
      JSON.stringify(value, (_k, v) =>
        v && typeof v === 'object' && !Array.isArray(v)
          ? Object.fromEntries(Object.entries(v).sort(([a], [b]) => (a < b ? -1 : a > b ? 1 : 0)))
          : v,
      ),
    )
    .digest('hex');
}
export type Mount = {
  kind: 'named' | 'anonymous' | 'bind' | 'tmpfs';
  source: string;
  target: string;
  rw: boolean;
};
export interface AppContainer {
  id: string;
  name: string;
  image: string;
  running: boolean;
  config: Record<string, unknown>;
  ports: { port: string; ip: string; host: string }[];
  mounts: Mount[];
  networks: { name: string; aliases: string[] }[];
  restart: { Name: string; MaximumRetryCount: number };
  readonlyRoot: boolean;
}
export interface FileReceipt {
  file: string;
  bytes: number;
  sha256: string;
}
export interface TreeReceipt {
  files: number;
  directories: number;
  bytes: number;
  digest: string;
}
export interface AppVolume {
  name: string;
  driver: string;
  copyable: boolean;
  writers: string[];
  consumers?: { name: string; state: string; writable: boolean }[];
  estimatedBytes?: number;
  archive?: FileReceipt;
  tree?: TreeReceipt;
}
export interface Manifest {
  version: 1;
  engine: string;
  created: number;
  containers: AppContainer[];
  networks: { name: string; driver: string; internal: boolean }[];
  volumes: AppVolume[];
  images: { id: string; platform: string; archive?: FileReceipt }[];
}
export interface CaptureInput {
  ids: string[];
  volumes: string[];
  offline: boolean;
  quiesced: boolean;
}
export interface RestoreInput {
  prefix: string;
  start: boolean;
  empty: boolean;
  portMap?: Record<string, { ip: string; host: string }>;
  networkMap?: Record<string, string>;
  volumeMap: Record<string, string>;
  bindMap: Record<string, string>;
}
export interface Action {
  kind: 'container' | 'network' | 'volume' | 'image' | 'port';
  name: string;
  action: string;
}
export function failureStatus(error: unknown) {
  return error instanceof Error &&
    (('code' in error &&
      ['ECONNRESET', 'EPIPE', 'ETIMEDOUT', 'ABORT_ERR'].includes(String(error.code))) ||
      ['AbortError', 'TimeoutError'].includes(error.name))
    ? 'UNKNOWN'
    : 'UNVERIFIED';
}
export type Journal = (
  kind: string,
  name: string,
  status: string,
  detail?: string,
) => Promise<void>;
export function summary(m: Manifest) {
  return {
    engine: m.engine,
    created: m.created,
    containers: m.containers.map(({ id, name, image, running, ports, mounts, networks }) => ({
      id,
      name,
      image,
      running,
      ports,
      mounts,
      networks: networks.map((n) => n.name),
    })),
    networks: m.networks,
    images: m.images,
    volumes: m.volumes,
  };
}
export function safePath(p: unknown): p is string {
  return (
    typeof p === 'string' &&
    /^\/(?:[^/\x00-\x1f]+\/)*[^/\x00-\x1f]+$/.test(p) &&
    !p.split('/').some((v) => v === '.' || v === '..') &&
    p.length < 1024
  );
}
export function safeBind(p: string) {
  return safePath(p) && /^\/(?:srv|opt|mnt|data)\//.test(p) && !p.endsWith('.sock');
}
