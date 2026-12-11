import { randomUUID } from 'node:crypto';
import type { Kysely, Transaction } from 'kysely';
import type { Database } from '../../core/database/schema';
import { activeMaintenance } from '../service-logs/maintenance-windows';
import type { NotificationsQuery } from '../notifications/notification.types';
import type { LinuxSample } from './linux-sample';

type Disk = LinuxSample['disks'][number];
type Point = [at: number, used: number, available: number];
type Policy = { usedPercent: number; consecutiveSamples: number };
const defaultPolicy: Policy = { usedPercent: 90, consecutiveSamples: 3 };
const bucketMs = 10 * 60_000;
const windowMs = 6 * 3600_000;

interface MountState extends Disk {
  boot: string;
  sampledAt: number;
  low: boolean;
  notified: boolean;
  streak: number;
  interrupted: boolean;
  points: Point[];
}

type Row = Database['mount_capacity_hosts'];
const policyOf = (row?: Row): Policy =>
  row
    ? { usedPercent: row.used_percent, consecutiveSamples: row.consecutive_samples }
    : defaultPolicy;
const statesOf = (row?: Row): MountState[] => (row ? JSON.parse(row.state_json) : []);
function measure(
  disk: Disk,
  previous: MountState | undefined,
  at: number,
  boot: string,
  hasBaseline: boolean,
  intervalSeconds: number,
  policy: Policy,
): MountState {
  const same =
    previous &&
    previous.source === disk.source &&
    previous.deviceId === disk.deviceId &&
    previous.mountId === disk.mountId &&
    (previous.mountKey || undefined) === (disk.mountKey || undefined) &&
    previous.readOnly === disk.readOnly &&
    previous.boot === boot
      ? previous
      : undefined;
  const identified = Boolean(disk.deviceId && disk.mountId);
  const continuous =
    identified &&
    same &&
    hasBaseline &&
    same.totalBytes === disk.totalBytes &&
    at > same.sampledAt &&
    at - same.sampledAt <= 3 * intervalSeconds * 1000
      ? same
      : undefined;
  const points = continuous?.points.filter(([time]) => at - time <= windowMs) ?? [];
  if (
    !points.length ||
    Math.floor(points[points.length - 1]![0] / bucketMs) !== Math.floor(at / bucketMs)
  ) {
    points.push([at, disk.usedBytes, disk.availableBytes]);
  }
  const oldStreak = continuous?.streak ?? 0;
  const lowReading = disk.usedPercent >= policy.usedPercent;
  const streak = lowReading
    ? Math.min(policy.consecutiveSamples, Math.max(0, oldStreak) + 1)
    : Math.max(-policy.consecutiveSamples, Math.min(0, oldStreak) - 1);
  // Preserve delivery state across a missing mountinfo observation without counting it.
  const incident =
    same ??
    (previous?.boot === boot &&
    previous.source === disk.source &&
    (!identified || !previous.mountId || !previous.deviceId)
      ? previous
      : undefined);
  const low =
    identified && Math.abs(streak) >= policy.consecutiveSamples
      ? lowReading
      : (incident?.low ?? false);
  return {
    ...disk,
    boot,
    sampledAt: at,
    points,
    low,
    notified: incident?.notified ?? false,
    streak: identified ? streak : 0,
    interrupted: continuous?.interrupted ?? Boolean(previous),
  };
}

function growth(state: MountState, fresh: boolean) {
  const noGrowth = { growthBytes: null, growthSince: null, exhaustionAt: null };
  if (!fresh) return { ...noGrowth, forecastReason: 'STALE' as const };
  if (!state.mountId || !state.deviceId)
    return { ...noGrowth, forecastReason: 'INSUFFICIENT' as const };
  if (state.readOnly) return { ...noGrowth, forecastReason: 'READ_ONLY' as const };
  const first = state.points[0];
  if (!first || first[0] >= state.sampledAt)
    return {
      ...noGrowth,
      forecastReason: state.interrupted ? ('DISCONTINUITY' as const) : ('INSUFFICIENT' as const),
    };
  const recent = {
    growthBytes: state.usedBytes - first[1],
    growthSince: first[0],
    exhaustionAt: null,
  };
  const span = state.sampledAt - first[0];
  // Representative points are ten minutes apart. The latest observation is always included.
  const points = [...state.points];
  if (points.at(-1)?.[0] !== state.sampledAt)
    points.push([state.sampledAt, state.usedBytes, state.availableBytes]);
  if (span < 30 * 60_000 || points.length < 4)
    return {
      ...recent,
      forecastReason: state.interrupted ? ('DISCONTINUITY' as const) : ('INSUFFICIENT' as const),
    };
  let increases = 0;
  for (let i = 1; i < points.length; i++) {
    const [, oldUsed, oldFree] = points[i - 1]!;
    const [, used, free] = points[i]!;
    if (free > oldFree || used < oldUsed)
      return { ...recent, forecastReason: 'NOT_GROWING' as const };
    if (free < oldFree && used > oldUsed) increases++;
  }
  const recentPoint = points[points.length - 3]!;
  if (increases < 3 || state.availableBytes >= recentPoint[2] || state.usedBytes <= recentPoint[1])
    return { ...recent, forecastReason: 'NOT_GROWING' as const };
  const depletion = first[2] - state.availableBytes;
  const estimate = Math.round(state.sampledAt + (state.availableBytes * span) / depletion);
  if (!Number.isSafeInteger(estimate) || estimate > 8.64e15)
    return { ...recent, forecastReason: 'INSUFFICIENT' as const };
  return { ...recent, exhaustionAt: estimate, forecastReason: 'ESTIMATED' as const };
}

// Invoked only after the existing monitor lease has committed its observation, in the same transaction.
export async function recordMountCapacity(
  tx: Transaction<Database>,
  serverId: string,
  sample: LinuxSample,
  at: number,
  hasBaseline: boolean,
  intervalSeconds: number,
) {
  const stored = await tx
    .selectFrom('mount_capacity_hosts')
    .selectAll()
    .where('server_id', '=', serverId)
    .executeTakeFirst();
  const previous = new Map(statesOf(stored).map((s) => [s.mount, s]));
  const policy = policyOf(stored);
  const states: MountState[] = [];
  const seen = new Set<string>();
  for (const disk of sample.disks) {
    if (
      seen.has(disk.mount) ||
      disk.totalBytes <= 0 ||
      disk.availableBytes > disk.totalBytes ||
      disk.usedBytes > disk.totalBytes ||
      !Number.isSafeInteger(disk.usedPercent)
    )
      continue;
    seen.add(disk.mount);
    states.push(
      measure(
        disk,
        previous.get(disk.mount),
        at,
        sample.boot,
        hasBaseline,
        intervalSeconds,
        policy,
      ),
    );
  }
  const changes = states.filter(
    (s) => s.mountId && s.deviceId && !s.readOnly && s.low !== s.notified,
  );
  if (changes.length && !(await activeMaintenance(tx, serverId, at))) {
    const users = await tx
      .selectFrom('users')
      .select('id')
      .where('status', '=', 'ACTIVE')
      .execute();
    for (const state of changes) {
      const id = randomUUID();
      await tx
        .insertInto('mount_capacity_events')
        .values({
          id,
          server_id: serverId,
          mount: state.mount,
          kind: state.low ? 'LOW' : 'RECOVERED',
          used_percent: state.usedPercent,
          available_bytes: state.availableBytes,
          created_at: at,
        })
        .execute();
      for (let i = 0; i < users.length; i += 100)
        await tx
          .insertInto('mount_capacity_notices')
          .values(
            users
              .slice(i, i + 100)
              .map((user) => ({ id: randomUUID(), event_id: id, user_id: user.id, read_at: null })),
          )
          .execute();
      state.notified = state.low;
    }
  }
  const state_json = JSON.stringify(states);
  await tx
    .insertInto('mount_capacity_hosts')
    .values({
      server_id: serverId,
      used_percent: policy.usedPercent,
      consecutive_samples: policy.consecutiveSamples,
      state_json,
    })
    .onConflict((c) => c.column('server_id').doUpdateSet({ state_json }))
    .execute();
}

export async function saveMountPolicy(tx: Transaction<Database>, serverId: string, policy: Policy) {
  const old = await tx
    .selectFrom('mount_capacity_hosts')
    .selectAll()
    .where('server_id', '=', serverId)
    .executeTakeFirst();
  if (
    old?.used_percent === policy.usedPercent &&
    old.consecutive_samples === policy.consecutiveSamples
  )
    return;
  const states = statesOf(old).map((s) => ({ ...s, streak: 0 }));
  const values = {
    used_percent: policy.usedPercent,
    consecutive_samples: policy.consecutiveSamples,
    state_json: JSON.stringify(states),
  };
  await tx
    .insertInto('mount_capacity_hosts')
    .values({ server_id: serverId, ...values })
    .onConflict((c) => c.column('server_id').doUpdateSet(values))
    .execute();
}

export async function readMountCapacity(
  db: Kysely<Database>,
  server: { serverId: string; status: string; sampledAt: number | null },
) {
  const row = await db
    .selectFrom('mount_capacity_hosts')
    .selectAll()
    .where('server_id', '=', server.serverId)
    .executeTakeFirst();
  const states = statesOf(row);
  const status = server.status === 'OK' && !states.length ? 'WAITING' : server.status;
  return {
    serverId: server.serverId,
    status,
    sampledAt: states[0]?.sampledAt ?? server.sampledAt,
    policy: policyOf(row),
    mounts: states.map((state) => {
      const {
        mount,
        source,
        mountId,
        deviceId,
        readOnly,
        totalBytes,
        availableBytes,
        usedBytes,
        usedPercent,
        sampledAt,
      } = state;
      const fresh = status === 'OK' && sampledAt === server.sampledAt;
      return {
        mount,
        source,
        mountId,
        deviceId,
        readOnly,
        totalBytes,
        availableBytes,
        usedBytes,
        usedPercent,
        sampledAt,
        status:
          !fresh || !mountId || !deviceId
            ? 'UNKNOWN'
            : readOnly
              ? 'READ_ONLY'
              : state.low
                ? 'LOW'
                : 'OK',
        ...growth(state, fresh),
      };
    }),
  };
}
export function capacityInbox(db: Kysely<Database>, userId: string) {
  return db
    .selectFrom('mount_capacity_notices as n')
    .innerJoin('mount_capacity_events as e', 'e.id', 'n.event_id')
    .innerJoin('servers as s', 's.id', 'e.server_id')
    .where('n.user_id', '=', userId);
}
export async function capacityNotices(
  db: Kysely<Database>,
  userId: string,
  filters: NotificationsQuery,
) {
  if (filters.projectId || filters.level === 'FAILURE') return [];
  const rows = await capacityInbox(db, userId)
    .select([
      'n.id',
      'n.read_at as readAt',
      'e.created_at as createdAt',
      'e.kind',
      'e.mount',
      'e.used_percent as usedPercent',
      'e.available_bytes as availableBytes',
      's.id as serverId',
      's.name as serverName',
    ])
    .$if(!!filters.level, (q) =>
      q.where('e.kind', '=', filters.level === 'WARNING' ? 'LOW' : 'RECOVERED'),
    )
    .$if(filters.unread !== undefined, (q) =>
      q.where('n.read_at', filters.unread === 'true' ? 'is' : 'is not', null),
    )
    .orderBy('e.created_at', 'desc')
    .orderBy('n.id', 'desc')
    .limit(200)
    .execute();
  return rows.map(({ id, readAt, createdAt, ...capacity }) => ({
    id,
    readAt,
    createdAt,
    stage: 'MOUNT_CAPACITY' as const,
    status: capacity.kind,
    level: capacity.kind === 'LOW' ? ('WARNING' as const) : ('NORMAL' as const),
    projectId: null,
    projectName: null,
    serviceId: null,
    serviceName: null,
    taskId: null,
    environmentId: null,
    environmentName: null,
    mailStatus: null,
    capacity,
  }));
}
