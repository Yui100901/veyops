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
import { RuntimeServices } from './runtime-services.service';
import { parseMountInventory } from './mount-inventory-data';
import { mountInventoryCommand } from './mount-inventory-collector';

const fields = [
  'id',
  'server_name as serverName',
  'started_at as startedAt',
  'finished_at as finishedAt',
  'status',
] as const;
const lease = 45000;
function present<T extends { startedAt: number; status: string }>(row: T) {
  return {
    ...row,
    status:
      row.status === 'RUNNING' && Date.now() - row.startedAt > lease ? 'INTERRUPTED' : row.status,
  };
}
@Injectable()
export class MountInventories {
  constructor(
    private readonly database: DatabaseService,
    private readonly servers: ServersService,
    private readonly ssh: SshService,
    private readonly runtime: RuntimeServices,
    private readonly audit: AuditService,
  ) {}
  async list(host: string) {
    await this.servers.get(host, true);
    return (
      await this.database.db
        .selectFrom('docker_mount_reports')
        .select(fields)
        .where('server_id', '=', host)
        .orderBy('started_at', 'desc')
        .orderBy('id', 'desc')
        .limit(8)
        .execute()
    ).map(present);
  }
  async detail(host: string, id: string) {
    const row = await this.database.db
      .selectFrom('docker_mount_reports')
      .select([...fields, 'report_json'])
      .where('server_id', '=', host)
      .where('id', '=', id)
      .executeTakeFirst();
    if (!row) throw new NotFoundException('盘点报告不存在');
    const { report_json, ...meta } = row;
    return { ...present(meta), report: report_json ? JSON.parse(report_json) : null };
  }
  async capture(host: string, user: string) {
    const db = this.database.db,
      id = randomUUID();
    const target = await db.transaction().execute(async (tx) => {
      await tx.updateTable('monitor_settings').set({ id: 1 }).where('id', '=', 1).execute();
      const server = await this.servers.get(host, false, tx);
      const now = Date.now();
      const active = await tx
        .selectFrom('docker_mount_reports')
        .select('server_id')
        .where('status', '=', 'RUNNING')
        .where('started_at', '>', now - lease)
        .execute();
      if (active.length >= 3 || active.some((a) => a.server_id === host))
        throw new ConflictException('已有盘点进行中，请稍后再试');
      await tx
        .insertInto('docker_mount_reports')
        .values({
          id,
          server_id: host,
          server_name: server.name,
          started_at: now,
          finished_at: null,
          status: 'RUNNING',
          report_json: null,
        })
        .execute();
      const keep = tx
        .selectFrom('docker_mount_reports')
        .select('id')
        .where('server_id', '=', host)
        .orderBy('started_at', 'desc')
        .orderBy('id', 'desc')
        .limit(8);
      await tx
        .deleteFrom('docker_mount_reports')
        .where('server_id', '=', host)
        .where('id', 'not in', keep)
        .execute();
      await this.audit.record(user, 'docker.mount-inventory', 'server', host, { reportId: id }, tx);
      return server;
    });
    let status = 'FAILED',
      data: string | null = null;
    try {
      let bytes = 0,
        stdout = '';
      const result = await this.ssh.execute(target, mountInventoryCommand, {
        signal: AbortSignal.timeout(22000),
        timeout: 19,
        onData(chunk, stream) {
          bytes += Buffer.byteLength(chunk);
          if (bytes > 800 * 1024) throw Error('output limit');
          if (stream === 'stdout') stdout += chunk;
        },
      });
      if (result.exitCode === 0 && !result.signal) {
        const sample = parseMountInventory(stdout);
        const links = await this.runtime.associations(
          host,
          sample.containers.map((c) => ({ ...c, type: 'DOCKER' as const })),
        );
        const containers = sample.containers.map((c, i) => ({
          id: c.id,
          name: c.name,
          state: c.state,
          hints: c.mounts === null ? c.hints : null,
          mounts: c.mounts,
          services: links[i]
            .filter((a) => a.serviceId)
            .map((a) => ({
              id: a.serviceId,
              name: a.serviceName,
              projectId: a.projectId,
              projectName: a.projectName,
              candidate: !!a.candidate,
            })),
        }));
        data = JSON.stringify({ ...sample, containers });
        status = sample.notes.length ? 'PARTIAL' : 'SUCCESS';
      }
    } catch {
      /* Store a failed attempt without remote stderr, command arguments or mount contents. */
    }
    await db
      .updateTable('docker_mount_reports')
      .set({ finished_at: Date.now(), status, report_json: data })
      .where('id', '=', id)
      .execute();
    return this.detail(host, id);
  }
}
@Controller('servers/:host/docker-mount-reports')
export class MountInventoryController {
  constructor(private readonly service: MountInventories) {}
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
