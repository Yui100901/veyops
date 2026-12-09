import { dockerEndpointKey } from '../../infrastructure/docker/endpoint';
import { DockerResources } from '../../infrastructure/docker/resources';
import { readContainerConfig, exportConfigs, type ContainerConfig } from './container-config';
import { dockerDiagnostic } from '../../infrastructure/docker/diagnostics';
import {
  dockerLogEntries,
  labels,
  type ContainerInspect,
} from '../../infrastructure/docker/containers';
import { EngineError } from '../../infrastructure/docker/engine';
import { engineInventory } from './engine-runtime';
import {
  BadGatewayException,
  BadRequestException,
  ConflictException,
  Injectable,
  NotFoundException,
} from '@nestjs/common';
import { DatabaseService } from '../../core/database/database.service';
import { SshService, type SshTarget, type SshOptions } from '../../infrastructure/ssh/ssh.service';
import { AuditService } from '../audit/audit.service';
import { ServersService } from '../servers/servers.service';
import { shellQuote } from '../pipelines/pipeline.validation';
import { journalUnavailable, redactLogMessage } from './host-log-reader';
import {
  bindJournalInvocation,
  changedJournalState,
  inventoryCommand,
  matchesRuntimeSelector,
  parseRuntimeInventory,
  parseRuntimeIdentity,
  runtimeIdentityCommand,
  type RuntimeIdentity,
  validateRuntimeId,
  serviceActionCommand,
  serviceLogsCommand,
  type HostRuntime,
  type RuntimeAction,
} from './host-runtime-inventory';
import type { Role } from '../auth/auth.decorators';
import { RuntimeLogSamples, sharePending } from './runtime-log-samples';
import { monitorLocations } from './monitor-activity';
import { parseMonitorSelector } from './monitor-selector';
import { ServiceLogsService } from './service-logs.service';
import type { ServiceLogType } from './service-log-config';

interface Association {
  candidate?: boolean;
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
  private readonly identities = new Map<string, Promise<RuntimeIdentity>>();
  private readonly samples = new RuntimeLogSamples();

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
    missing?: RegExp,
  ) {
    let result;
    let diagnostic = '';
    try {
      result = await this.ssh.execute(
        target,
        'sh -c ' + shellQuote('export LC_ALL=C SYSTEMD_COLORS=0\n' + script),
        {
          timeout,
          captureStdout: true,
          ...options,
          onData: missing
            ? (chunk, stream) => {
                if (stream === 'stderr') diagnostic = (diagnostic + chunk).slice(-2000);
              }
            : options.onData,
        },
      );
    } catch {
      throw new BadGatewayException(failure + '，请检查 SSH 连接、主机指纹和账号权限');
    }
    if (result.exitCode === 0 && !result.signal && result.stdout !== undefined)
      return result.stdout;
    if (missing?.test(diagnostic)) throw new NotFoundException('服务器上未找到该实例，请刷新清单');
    throw new BadGatewayException(failure + '，请确认服务可用且 SSH 账号有操作权限');
  }
  async inventory(target: SshTarget, type: ServiceLogType, signal?: AbortSignal) {
    if (type === 'DOCKER')
      return this.ssh
        .withDocker(target, { timeout: 15, signal }, engineInventory)
        .catch((error) => {
          throw new BadGatewayException(
            dockerDiagnostic(error, '无法读取 Docker 清单，请检查 Socket、转发和权限'),
          );
        });
    const output = await this.execute(target, inventoryCommand(), '无法读取 systemd 清单', 15, {
      signal,
    });
    try {
      return parseRuntimeInventory(output);
    } catch {
      throw new BadGatewayException('服务器返回的服务清单格式无效');
    }
  }
  async containerConfigs(serverId: string, input: string) {
    const ids = typeof input === 'string' ? input.split(',') : [];
    if (
      !ids.length ||
      ids.length > 16 ||
      new Set(ids).size !== ids.length ||
      ids.some((id) => !/^[a-f0-9]{64}$/.test(id))
    )
      throw new BadRequestException('请选择 1 至 16 个不同的容器实例');
    const target = await this.servers.get(serverId);
    return this.ssh.withDocker(target, { timeout: 30 }, async (engine) => {
      const configs: { id: string; config: ContainerConfig }[] = [];
      const errors: { id: string; message: string }[] = [];
      for (const id of ids) {
        try {
          configs.push({ id, config: await readContainerConfig(engine, id) });
        } catch (err) {
          errors.push({
            id,
            message:
              err instanceof EngineError && err.status === 404
                ? '容器或镜像已删除'
                : '无法读取配置，请刷新实例清单',
          });
        }
      }
      return {
        configs,
        errors,
        ...exportConfigs(configs.map((r) => r.config)),
        observedAt: Date.now(),
      };
    });
  }
  async associations(serverId: string, items: RuntimeIdentity[]) {
    if (!items.length) return [];
    const db = this.store.db;
    const runtimeNameOf = (item: RuntimeIdentity) =>
      item.type === 'DOCKER'
        ? item.runtimeLabel || item.name
        : item.name.slice(0, -'.service'.length);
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
        .$if(items.length === 1, (q) => q.where('s.runtime_name', '=', runtimeNameOf(items[0]!)))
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
      const definition = byRuntime.get(runtimeNameOf(item));
      if (definition && !associations.length) {
        associations.push({
          ...definition,
          locationId: null,
          monitorEnabled: false,
          ...(!item.runtimeLabel && { candidate: true }),
        });
      }
      return associations;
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
    const links = await this.associations(serverId, items);
    return {
      items: items.map(({ id, name, type, image, status, active, detail, composeProject }, i) => ({
        id,
        name,
        type,
        image,
        status,
        active,
        detail,
        associations: links[i]!,
        ...(composeProject && { composeProject }),
      })),
      errors,
      observedAt: Date.now(),
    };
  }
  private async find(target: SshTarget, type: ServiceLogType, id: string) {
    if (type === 'DOCKER') {
      validateRuntimeId(type, id);
      const { value, engineId } = await this.ssh
        .withDocker(target, { timeout: 15, singleConnection: true }, async (e) => {
          const api = new DockerResources(e);
          return {
            engineId: await api.identity(),
            value: await api.container<ContainerInspect>(id),
          };
        })
        .catch((error) => {
          if (error instanceof EngineError && error.status === 404)
            throw new NotFoundException('服务器上未找到该实例，请刷新清单');
          throw new BadGatewayException(dockerDiagnostic(error, '无法核验 Docker 实例'));
        });
      if (value.Id !== id) throw new NotFoundException('容器身份已改变');
      return {
        type,
        id,
        name: value.Name.replace(/^\//, ''),
        engineId,
        tty: value.Config.Tty,
        logDriver: value.HostConfig?.LogConfig?.Type,
        ...labels(value.Config.Labels),
      };
    }
    const output = await this.execute(
      target,
      runtimeIdentityCommand(type, id),
      '无法核验实例',
      15,
      {},
      /(?:unit .+ (?:could not be found|not found)|no such unit)/i,
    );
    let item: RuntimeIdentity | null;
    try {
      item = parseRuntimeIdentity(type, id, output);
    } catch {
      throw new BadGatewayException('服务器返回的实例信息无效');
    }
    if (!item) throw new NotFoundException('服务器上未找到该实例，请刷新清单');
    return item;
  }
  async tail(
    serverId: string,
    type: ServiceLogType,
    id: string,
    limit: number,
    role: Role,
    cursor?: string,
  ) {
    validateRuntimeId(type, id);
    if (!Number.isInteger(limit) || limit < 1 || limit > 200)
      throw new BadRequestException('日志行数须为 1 至 200');
    const command = type === 'SYSTEMD' ? serviceLogsCommand(type, id, limit) : '';
    const target =
      type === 'DOCKER' ? await this.servers.sshTarget(serverId) : await this.servers.get(serverId);
    const identityScope = this.samples.digest([
      role,
      type,
      id,
      target.id,
      target.host,
      target.port,
      target.username,
      target.hostKeyFingerprint,
      target.credentialId,
      target.updatedAt,
      target.dockerSocketPath,
      'credentialNonce' in target ? target.credentialNonce : null,
    ]);
    const item = await sharePending(this.identities, identityScope, () =>
      this.find(target, type, id),
    );
    const [associations] = await this.associations(serverId, [item]);
    const services = new Map(
      associations!.filter((a) => a.serviceId).map((a) => [a.serviceId, a.projectId]),
    );
    const values = await Promise.all([
      this.logs.redactionValues(null, null, target.credentialId),
      ...Array.from(services, ([serviceId, projectId]) =>
        this.logs.redactionValues(projectId, serviceId),
      ),
    ]);
    const secrets = [...new Set(values.flat())].sort();
    const scope = this.samples.digest([identityScope, item, limit, [...services], secrets]);
    return this.samples.get(scope, cursor, () =>
      type === 'DOCKER'
        ? this.ssh
            .withDocker(target, { timeout: 15, singleConnection: true }, async (e) => {
              if ((await new DockerResources(e).identity()) !== item.engineId)
                throw new ConflictException('Docker 引擎已变化，请刷新实例清单');
              return (
                await dockerLogEntries(e, id, item.tty === true, {
                  tail: limit,
                  limit,
                  driver: item.logDriver,
                })
              )
                .map(
                  ({ source, text }) =>
                    (source === 'combined' ? '' : '[' + source + '] ') +
                    redactLogMessage(text, secrets),
                )
                .map((s) => (s.length > 8192 ? s.slice(0, 8192) + '…' : s));
            })
            .catch((error) => {
              if (error instanceof ConflictException) throw error;
              throw new BadGatewayException(
                dockerDiagnostic(error, '无法读取 Docker 日志，请核对日志驱动和权限'),
              );
            })
        : this.readLines(target, type, bindJournalInvocation(command, item), limit, secrets),
    );
  }
  private async readLines(
    target: SshTarget,
    type: ServiceLogType,
    command: string,
    limit: number,
    secrets: string[],
  ) {
    let diagnostic = '';
    let output: string;
    try {
      output = await this.execute(target, command, '无法读取实例日志', 15, {
        onData: (text, stream) => {
          if (stream === 'stderr') diagnostic = (diagnostic + text).slice(-2000);
        },
      });
    } catch (error) {
      if (type === 'SYSTEMD' && diagnostic.split(/\r?\n/).includes(changedJournalState))
        throw new ConflictException('读取期间服务实例已改变，请刷新后重试');
      throw error;
    }
    if (type === 'SYSTEMD' && journalUnavailable(diagnostic))
      throw new BadGatewayException('无法访问系统日志，请核对 journal 存储和读取权限');
    const clean = redactLogMessage(output, secrets);
    const lines = clean.split(/\r?\n/);
    if (lines.at(-1) === '') lines.pop();
    if (type === 'SYSTEMD' && lines.length === 1 && lines[0] === '-- No entries --') lines.pop();
    return lines.slice(-limit).map((s) => (s.length > 8192 ? s.slice(0, 8192) + '…' : s));
  }
  private async expireOperations(serverId: string) {
    // A worker may exit after SSH accepted the command. Never re-dispatch an abandoned claim.
    await this.store.db
      .updateTable('runtime_operations')
      .set({ status: 'UNCERTAIN' })
      .where('server_id', '=', serverId)
      .where('status', '=', 'PROCESSING')
      .where('created_at', '<', Date.now() - 150_000)
      .execute();
  }
  async operations(serverId: string) {
    await this.expireOperations(serverId);
    return this.store.db
      .selectFrom('runtime_operations')
      .selectAll()
      .where('server_id', '=', serverId)
      .orderBy('created_at', 'desc')
      .orderBy('id', 'desc')
      .limit(20)
      .execute();
  }
  async operation(serverId: string, id: string) {
    await this.expireOperations(serverId);
    const row = await this.store.db
      .selectFrom('runtime_operations')
      .selectAll()
      .where('id', '=', id)
      .where('server_id', '=', serverId)
      .executeTakeFirst();
    if (!row) throw new NotFoundException('找不到该服务操作');
    return row;
  }
  async inspectOperation(serverId: string, id: string) {
    const row = await this.operation(serverId, id);
    const observed = await (async () => {
      if (row.type === 'DOCKER') {
        if (!row.engine_id) return 'UNAVAILABLE';
        const target = await this.servers.sshTarget(serverId);
        return this.ssh.withDocker(
          target,
          { timeout: 15, singleConnection: true },
          async (engine) => {
            if ((await new DockerResources(engine).identity()) !== row.engine_id)
              return 'UNAVAILABLE';
            return (
              (await engineInventory(engine)).find((i) => i.id === row.instance_id)?.status ??
              'MISSING'
            );
          },
        );
      }
      const items = await this.inventory(await this.servers.get(serverId), row.type);
      return items.find((i) => i.id === row.instance_id)?.status ?? 'MISSING';
    })().catch(() => 'UNAVAILABLE');
    await this.store.db
      .updateTable('runtime_operations')
      .set({ observed, observed_at: Date.now() })
      .where('id', '=', id)
      .execute();
    return this.operation(serverId, id);
  }
  async control(
    serverId: string,
    type: ServiceLogType,
    id: string,
    action: RuntimeAction,
    userId: string,
    requestId: string,
    newName?: string,
  ) {
    validateRuntimeId(type, id);
    const editing = action === 'RENAME' || action === 'REMOVE';
    if (
      action === 'RENAME'
        ? typeof newName !== 'string' || !/^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,127}$/.test(newName)
        : newName !== undefined
    )
      throw new BadRequestException('重命名需要有效的新名称');
    if (editing ? type !== 'DOCKER' : !['START', 'STOP', 'RESTART'].includes(action))
      throw new BadRequestException('服务操作无效');
    const command = type === 'SYSTEMD' ? serviceActionCommand(type, id, action) : '';
    const db = this.store.db;
    const previous = () =>
      db
        .selectFrom('runtime_operations')
        .selectAll()
        .where('id', '=', requestId)
        .executeTakeFirst();
    const replay = async () => {
      const row = await previous();
      if (!row) return;
      if (
        row.actor_id !== userId ||
        row.server_id !== serverId ||
        row.type !== type ||
        row.instance_id !== id ||
        row.action !== action ||
        (action === 'RENAME' && row.name !== newName)
      )
        throw new ConflictException('该请求标识已用于另一项操作');
      const current = await this.operation(serverId, requestId);
      return current.status === 'UNCERTAIN' ? this.inspectOperation(serverId, requestId) : current;
    };
    const saved = await replay();
    if (saved) return saved;
    const target =
      type === 'DOCKER' ? await this.servers.sshTarget(serverId) : await this.servers.get(serverId);
    const item = await this.find(target, type, id);
    if (editing && item.composeProject)
      throw new ConflictException(
        '该容器由 Compose 项目 ' + item.composeProject + ' 管理，请在项目发布中修改',
      );
    const [associations] = await this.associations(serverId, [item]);
    const detail = {
      operationId: requestId,
      type,
      instance: id,
      name: item.name,
      action,
      ...(newName && { newName }),
    };
    await this.expireOperations(serverId);
    const acquired = await db.transaction().execute(async (tx) => {
      const claim = await tx
        .insertInto('runtime_operations')
        .values({
          id: requestId,
          actor_id: userId,
          server_id: serverId,
          instance_id: id,
          name: newName ?? item.name,
          type,
          action,
          engine_id: item.engineId ?? null,
          status: 'PROCESSING',
          observed: null,
          observed_at: null,
          created_at: Date.now(),
        })
        .onConflict((c) => c.doNothing())
        .returning('id')
        .executeTakeFirst();
      if (claim) {
        const links = associations.flatMap((a) =>
          a.locationId && !a.candidate
            ? [
                {
                  operation_id: requestId,
                  location_id: a.locationId,
                  project_id: a.projectId,
                  service_id: a.serviceId,
                },
              ]
            : [],
        );
        if (links.length) await tx.insertInto('runtime_change_links').values(links).execute();
        await this.audit.record(userId, 'runtime_service.request', 'server', serverId, detail, tx);
      }
      return Boolean(claim);
    });
    if (!acquired) {
      const recorded = await replay();
      if (recorded) return recorded;
      throw new ConflictException('此实例有另一项操作正在处理，可在最近操作中核对状态');
    }
    let status: 'SUCCEEDED' | 'FAILED' | 'UNCERTAIN' = 'UNCERTAIN';
    let dispatched = false;
    try {
      if (type === 'DOCKER') {
        await this.ssh.withDocker(target, { timeout: 90, singleConnection: true }, async (e) => {
          const resources = new DockerResources(e);
          if (
            dockerEndpointKey(await this.servers.sshTarget(serverId)) !==
              dockerEndpointKey(target) ||
            (await resources.identity()) !== item.engineId
          )
            throw new ConflictException('Docker 引擎已变化');
          if (editing) {
            const c = await resources.container(id);
            if (c.Id !== id || c.Config.Labels?.['com.docker.compose.project'])
              throw new ConflictException('实例身份或项目归属已变化');
            if (action === 'REMOVE' && !['created', 'exited', 'dead'].includes(c.State.Status))
              throw new ConflictException('请先停止容器');
            dispatched = true;
            if (action === 'REMOVE') await resources.removeStopped(id);
            else await resources.rename(id, newName!);
          } else {
            dispatched = true;
            await resources.control(id, action as 'START' | 'STOP' | 'RESTART');
          }
        });
        status = 'SUCCEEDED';
      } else {
        const result = await this.ssh.execute(target, 'sh -c ' + shellQuote(command), {
          timeout: 90,
          captureStdout: true,
        });
        if (!result.signal && typeof result.exitCode === 'number')
          status = result.exitCode === 0 ? 'SUCCEEDED' : 'FAILED';
      }
    } catch (error) {
      if ((type === 'DOCKER' && !dispatched) || error instanceof ConflictException)
        status = 'FAILED';
      if (error instanceof EngineError && error.status >= 400 && error.status < 500)
        status = 'FAILED';
      if (error instanceof EngineError && error.status === 304 && action !== 'RESTART')
        status = 'SUCCEEDED';
    }
    await db.transaction().execute(async (tx) => {
      await tx
        .updateTable('runtime_operations')
        .set({ status })
        .where('id', '=', requestId)
        .execute();
      await this.audit.record(
        userId,
        'runtime_service.' + action.toLowerCase(),
        'server',
        serverId,
        { ...detail, status, success: status === 'SUCCEEDED' },
        tx,
      );
    });
    return this.inspectOperation(serverId, requestId);
  }
}
