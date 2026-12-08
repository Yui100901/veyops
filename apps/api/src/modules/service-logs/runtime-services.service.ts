import { BadGatewayException, Injectable, NotFoundException } from '@nestjs/common';
import { randomUUID } from 'node:crypto';
import { DatabaseService } from '../../core/database/database.service';
import { SshService, type SshTarget, type SshOptions } from '../../infrastructure/ssh/ssh.service';
import { AuditService } from '../audit/audit.service';
import { ServersService } from '../servers/servers.service';
import { shellQuote } from '../pipelines/pipeline.validation';
import { journalUnavailable, redactLogMessage } from './host-log-reader';
import {
  inventoryCommand,
  matchesRuntimeSelector,
  parseRuntimeInventory,
  serviceActionCommand,
  serviceLogsCommand,
  validateRuntimeId,
  type HostRuntime,
  type RuntimeAction,
} from './host-runtime-inventory';
import { monitorLocations } from './monitor-activity';
import { parseMonitorSelector } from './monitor-selector';
import { ServiceLogsService } from './service-logs.service';
import type { ServiceLogType } from './service-log-config';

interface Association {
  monitorId: string | null;
  monitorName: string | null;
  locationId: string | null;
  projectId: string | null;
  projectName: string | null;
  serviceId: string | null;
  serviceName: string | null;
  monitorEnabled: boolean;
}
const runtimeTypes: ServiceLogType[] = ['DOCKER', 'SYSTEMD'];
@Injectable()
export class RuntimeServices {
  constructor(
    private readonly store: DatabaseService,
    private readonly ssh: SshService,
    private readonly servers: ServersService,
    private readonly logs: ServiceLogsService,
    private readonly audit: AuditService,
  ) {}

  private async execute(
    target: SshTarget,
    script: string,
    failure: string,
    timeout = 15,
    options: Pick<SshOptions, 'signal' | 'onData'> = {},
  ) {
    try {
      const result = await this.ssh.execute(
        target,
        'sh -c ' + shellQuote('export LC_ALL=C SYSTEMD_COLORS=0\n' + script),
        {
          timeout,
          captureStdout: true,
          ...options,
        },
      );
      if (result.exitCode === 0 && !result.signal && result.stdout !== undefined)
        return result.stdout;
    } catch {
      throw new BadGatewayException(failure + '，请检查 SSH 连接、主机指纹和账号权限');
    }
    throw new BadGatewayException(failure + '，请确认服务可用且 SSH 账号有操作权限');
  }
  async inventory(target: SshTarget, type: ServiceLogType, signal?: AbortSignal) {
    const output = await this.execute(
      target,
      inventoryCommand(type),
      '无法读取 ' + (type === 'DOCKER' ? 'Docker' : 'systemd') + ' 清单',
      15,
      { signal },
    );
    try {
      return parseRuntimeInventory(type, output);
    } catch {
      throw new BadGatewayException('服务器返回的服务清单格式无效');
    }
  }
  private async withAssociations(serverId: string, items: HostRuntime[]) {
    if (!items.length) return [];
    const db = this.store.db;
    const [locations, definitions] = await Promise.all([
      monitorLocations(db)
        .where('l.server_id', '=', serverId)
        .where('l.removed_at', 'is', null)
        .select([
          'l.id as locationId',
          'l.monitor_enabled',
          'l.selector_json',
          'l.type',
          'm.id as monitorId',
          'm.name as monitorName',
          'm.runtime_name',
          's.id as serviceId',
          's.name as serviceName',
          'p.id as projectId',
          'p.name as projectName',
        ])
        .orderBy('m.name')
        .orderBy('l.id')
        .execute(),
      db
        .selectFrom('services as s')
        .innerJoin('projects as p', 'p.id', 's.project_id')
        .leftJoin('service_monitors as m', 'm.service_id', 's.id')
        .where('s.archived_at', 'is', null)
        .where('p.deleted_at', 'is', null)
        .select([
          's.id as serviceId',
          's.name as serviceName',
          's.runtime_name',
          'p.id as projectId',
          'p.name as projectName',
          'm.id as monitorId',
          'm.name as monitorName',
        ])
        .execute(),
    ]);
    const configured = locations.map(
      ({ selector_json, monitor_enabled, runtime_name, type, ...association }) => ({
        type,
        runtimeName: runtime_name,
        selector: parseMonitorSelector(JSON.parse(selector_json), type, runtime_name),
        association: { ...association, monitorEnabled: Boolean(monitor_enabled) },
      }),
    );
    const byRuntime = new Map(
      definitions.map(({ runtime_name, ...definition }) => [runtime_name, definition]),
    );
    return items.map((item) => {
      const associations: Association[] = configured
        .filter(
          (location) =>
            location.type === item.type &&
            matchesRuntimeSelector(item, location.selector, location.runtimeName),
        )
        .map((r) => r.association);
      const runtimeName =
        item.type === 'DOCKER'
          ? item.runtimeLabel || item.name
          : item.name.slice(0, -'.service'.length);
      const definition = byRuntime.get(runtimeName);
      if (definition && !associations.some((a) => a.serviceId === definition.serviceId)) {
        associations.push({ ...definition, locationId: null, monitorEnabled: false });
      }
      const { id, name, type, image, status, active, detail } = item;
      return { id, name, type, image, status, active, detail, associations };
    });
  }
  async list(serverId: string, type?: ServiceLogType) {
    const target = await this.servers.get(serverId);
    const types = type ? [type] : runtimeTypes;
    const results = await Promise.allSettled(types.map((t) => this.inventory(target, t)));
    const errors: { type: ServiceLogType; message: string }[] = [];
    const items: HostRuntime[] = [];
    results.forEach((result, index) => {
      if (result.status === 'fulfilled') items.push(...result.value);
      else
        errors.push({
          type: types[index]!,
          message:
            result.reason instanceof BadGatewayException
              ? result.reason.message
              : '无法获取服务清单',
        });
    });
    return { items: await this.withAssociations(serverId, items), errors, observedAt: Date.now() };
  }
  private async find(target: SshTarget, type: ServiceLogType, id: string) {
    validateRuntimeId(type, id);
    const item = (await this.inventory(target, type)).find((r) => r.id === id);
    if (!item) throw new NotFoundException('服务器上未找到该实例，请刷新清单');
    return item;
  }
  async tail(serverId: string, type: ServiceLogType, id: string, limit: number) {
    const command = serviceLogsCommand(type, id, limit);
    const target = await this.servers.get(serverId);
    const item = await this.find(target, type, id);
    const [linked] = await this.withAssociations(serverId, [item]);
    const services = new Map(
      linked!.associations.filter((a) => a.serviceId).map((a) => [a.serviceId, a.projectId]),
    );
    const values = await Promise.all([
      this.logs.redactionValues(null, null, target.credentialId),
      ...Array.from(services, ([serviceId, projectId]) =>
        this.logs.redactionValues(projectId, serviceId),
      ),
    ]);
    let diagnostic = '';
    const output = await this.execute(target, command, '无法读取实例日志', 15, {
      onData: (text, stream) => {
        if (stream === 'stderr') diagnostic = (diagnostic + text).slice(-2000);
      },
    });
    if (type === 'SYSTEMD' && journalUnavailable(diagnostic))
      throw new BadGatewayException('无法访问系统日志，请核对 journal 存储和读取权限');
    const clean = redactLogMessage(output, [...new Set(values.flat())]);
    const lines = clean.split(/\r?\n/);
    if (lines.at(-1) === '') lines.pop();
    if (type === 'SYSTEMD' && lines.length === 1 && lines[0] === '-- No entries --') lines.pop();
    return {
      lines: lines.slice(-limit).map((s) => (s.length > 8192 ? s.slice(0, 8192) + '…' : s)),
      observedAt: Date.now(),
    };
  }
  async control(
    serverId: string,
    type: ServiceLogType,
    id: string,
    action: RuntimeAction,
    userId: string,
  ) {
    const command = serviceActionCommand(type, id, action);
    const target = await this.servers.get(serverId);
    const item = await this.find(target, type, id);
    const detail = { operationId: randomUUID(), type, instance: id, name: item.name, action };
    await this.audit.record(userId, 'runtime_service.request', 'server', serverId, detail);
    const operation = 'runtime_service.' + action.toLowerCase();
    try {
      await this.execute(target, command, '服务操作未确认成功，请刷新运行状态', 90);
    } catch (error) {
      await this.audit.record(userId, operation, 'server', serverId, { ...detail, success: false });
      throw error;
    }
    await this.audit.record(userId, operation, 'server', serverId, { ...detail, success: true });
    return { type, id, action };
  }
}
