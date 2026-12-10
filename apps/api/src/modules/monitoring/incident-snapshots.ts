import { listContainers } from '../../infrastructure/docker/containers';
import {
  ConflictException,
  Controller,
  Get,
  Injectable,
  NotFoundException,
  Param,
  ParseUUIDPipe,
  Post,
  Req,
} from '@nestjs/common';
import { randomUUID } from 'node:crypto';
import { DatabaseService } from '../../core/database/database.service';
import { SshService } from '../../infrastructure/ssh/ssh.service';
import { AuditService } from '../audit/audit.service';
import { Roles } from '../auth/auth.decorators';
import type { AuthRequest } from '../auth/auth.guard';
import { ServersService } from '../servers/servers.service';
import { incidentCommand } from './incident-sampler';
import { parseIncident } from './incident-data';
const leaseMs = 30_000;
const fields = [
  'id',
  'server_name as serverName',
  'started_at as startedAt',
  'finished_at as finishedAt',
  'status',
] as const;
function present<T extends { status: string; startedAt: number }>(r: T) {
  return {
    ...r,
    status:
      r.status === 'RUNNING' && Date.now() - r.startedAt >= leaseMs ? 'INTERRUPTED' : r.status,
  };
}
@Injectable()
export class IncidentSnapshots {
  constructor(
    private readonly database: DatabaseService,
    private readonly servers: ServersService,
    private readonly ssh: SshService,
    private readonly audit: AuditService,
  ) {}
  async list(host: string) {
    await this.servers.get(host, true);
    const rows = await this.database.db
      .selectFrom('incident_snapshots')
      .select(fields)
      .where('server_id', '=', host)
      .orderBy('started_at', 'desc')
      .orderBy('id')
      .limit(20)
      .execute();
    return rows.map(present);
  }
  async detail(host: string, id: string) {
    const row = await this.database.db
      .selectFrom('incident_snapshots')
      .select([...fields, 'data_json'])
      .where('id', '=', id)
      .where('server_id', '=', host)
      .executeTakeFirst();
    if (!row) throw new NotFoundException('现场快照不存在');
    const { data_json, ...meta } = row;
    return { ...present(meta), data: data_json ? JSON.parse(data_json) : null };
  }
  async capture(host: string, user: string) {
    const db = this.database.db,
      id = randomUUID();
    const target = await db.transaction().execute(async (tx) => {
      await tx.updateTable('monitor_settings').set({ id: 1 }).where('id', '=', 1).execute();
      const server = await this.servers.get(host, false, tx);
      const settings = await tx
        .selectFrom('monitor_settings')
        .select(['enabled', 'concurrency'])
        .where('id', '=', 1)
        .executeTakeFirstOrThrow();
      const prefs = await tx
        .selectFrom('monitor_hosts')
        .select('enabled')
        .where('server_id', '=', host)
        .executeTakeFirst();
      if (!settings.enabled || prefs?.enabled === 0) throw new ConflictException('资源监控已关闭');
      const started = Date.now();
      const running = await tx
        .selectFrom('incident_snapshots')
        .select('server_id')
        .where('finished_at', 'is', null)
        .where('started_at', '>', started - leaseMs)
        .execute();
      if (
        running.some((r) => r.server_id === host) ||
        running.length >= Math.min(settings.concurrency, 3)
      )
        throw new ConflictException('现场采集中，请稍后重试');
      await tx
        .insertInto('incident_snapshots')
        .values({
          id,
          server_id: host,
          server_name: server.name,
          started_at: started,
          finished_at: null,
          status: 'RUNNING',
          data_json: null,
        })
        .execute();
      const keep = tx
        .selectFrom('incident_snapshots')
        .select('id')
        .where('server_id', '=', host)
        .orderBy('started_at', 'desc')
        .orderBy('id')
        .limit(20);
      await tx
        .deleteFrom('incident_snapshots')
        .where('server_id', '=', host)
        .where('id', 'not in', keep)
        .execute();
      await this.audit.record(
        user,
        'monitor.incident.capture',
        'server',
        host,
        { snapshotId: id },
        tx,
      );
      return server;
    });
    let status = 'FAILED',
      data: string | null = null;
    try {
      let output = '';
      let bytes = 0;
      const result = await this.ssh.execute(target, incidentCommand, {
        timeout: 15,
        signal: AbortSignal.timeout(18000),
        onData(chunk, stream) {
          bytes += Buffer.byteLength(chunk);
          if (bytes > 256 * 1024) throw new Error('output limit');
          if (stream === 'stdout') output += chunk;
        },
      });
      if (result.exitCode === 0 && !result.signal) {
        const hostSample = JSON.parse(output);
        let coverage: string[] = [];
        try {
          const items = await this.ssh.withDocker(target, { timeout: 5 }, listContainers);
          const running = items.filter((c) => c.State === 'running');
          const mappings = running.slice(0, 64).flatMap((c) =>
            (c.Ports ?? []).map((p) => ({
              id: c.Id,
              name: c.Names[0]?.replace(/^\//, '').slice(0, 100),
              spec: p.PrivatePort + '/' + p.Type,
              address: p.IP ?? null,
              port: p.PublicPort ?? null,
            })),
          );
          if (running.length > 64 || mappings.length > 256) coverage = ['DOCKER_LIMIT'];
          hostSample.docker = mappings.slice(0, 256);
          parseIncident(JSON.stringify(hostSample));
        } catch {
          hostSample.docker = [];
          coverage = ['DOCKER_PARTIAL'];
        }
        hostSample.notes.push(...coverage);
        const parsed = parseIncident(JSON.stringify(hostSample));
        data = JSON.stringify(parsed);
        status = parsed.notes.length ? 'PARTIAL' : 'SUCCESS';
      }
    } catch {
      /* Persist only the outcome; SSH and interpreter error text can include host data. */
    }
    const finished = Date.now();
    const saved = await db
      .updateTable('incident_snapshots')
      .set({ finished_at: finished, data_json: data, status })
      .where('id', '=', id)
      .where('status', '=', 'RUNNING')
      .where('started_at', '>', finished - leaseMs)
      .executeTakeFirst();
    if (saved.numUpdatedRows === 0n)
      await db
        .updateTable('incident_snapshots')
        .set({ finished_at: finished, status: 'INTERRUPTED', data_json: null })
        .where('id', '=', id)
        .where('finished_at', 'is', null)
        .execute();
    return this.detail(host, id);
  }
}
@Controller('monitoring/servers/:host/snapshots')
export class IncidentController {
  constructor(private readonly service: IncidentSnapshots) {}
  @Get() list(@Param('host', ParseUUIDPipe) host: string) {
    return this.service.list(host);
  }
  @Get(':id') detail(
    @Param('host', ParseUUIDPipe) host: string,
    @Param('id', ParseUUIDPipe) id: string,
  ) {
    return this.service.detail(host, id);
  }
  @Post() @Roles('ADMIN', 'OPERATOR') capture(
    @Param('host', ParseUUIDPipe) host: string,
    @Req() req: AuthRequest,
  ) {
    return this.service.capture(host, req.user.id);
  }
}
