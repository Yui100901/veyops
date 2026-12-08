import { recordConfigurationSamples } from './configuration-inspection-history';
import {
  BadRequestException,
  ConflictException,
  Injectable,
  Logger,
  NotFoundException,
} from '@nestjs/common';
import { createHash, randomUUID } from 'node:crypto';
import type { Kysely, Transaction } from 'kysely';
import { DatabaseService } from '../../core/database/database.service';
import type { Database } from '../../core/database/schema';
import type { SshTarget } from '../../infrastructure/ssh/ssh.service';
import { AuditService } from '../audit/audit.service';
import {
  configurationFields,
  type ConfigurationFacts,
  type ConfigurationField,
} from './configuration-comparison';
import {
  ConfigurationCollectorService,
  type ConfigurationCycle,
  type ConfigurationSample,
} from './configuration-collector.service';
import {
  type ConfigurationBaseline,
  type ConfigurationReport,
  type InspectionSummary,
} from './configuration-inspection-report';
import type {
  ConfirmBaselineInput,
  InspectionInput,
  InspectionQuery,
  UpdateInspectionScheduleInput,
} from './configuration-inspections.dto';

const allFields = Object.keys(configurationFields) as ConfigurationField[];
const guardLifetime = 60_000;
type Due = {
  groupId: string;
  version: number;
  nextAt: number;
  intervalMinutes: number;
  tickAt: number;
  owner: string;
};

@Injectable()
export class ConfigurationInspectionsService {
  private readonly logger = new Logger(ConfigurationInspectionsService.name);
  constructor(
    private readonly database: DatabaseService,
    private readonly collector: ConfigurationCollectorService,
    private readonly audit: AuditService,
  ) {}

  async baselines() {
    const rows = await this.database.db
      .selectFrom('configuration_baselines as b')
      .innerJoin('server_groups as g', 'g.id', 'b.group_id')
      .select(['b.baseline_json', 'g.name'])
      .where('b.current_version', '=', 1)
      .orderBy('g.name')
      .orderBy('g.id')
      .execute();
    return rows.map((row) => ({
      ...(JSON.parse(row.baseline_json) as ConfigurationBaseline),
      groupName: row.name,
    }));
  }

  async history({ groupId, page = 1 }: InspectionQuery) {
    const pageSize = 20;
    const query = this.database.db
      .selectFrom('configuration_inspections')
      .$if(Boolean(groupId), (q) => q.where('group_id', '=', groupId!));
    const [count, rows] = await Promise.all([
      query.select((eb) => eb.fn.countAll<number>().as('total')).executeTakeFirstOrThrow(),
      query
        .select('summary_json')
        .orderBy('created_at', 'desc')
        .orderBy('id', 'desc')
        .offset((page - 1) * pageSize)
        .limit(pageSize)
        .execute(),
    ]);
    return {
      page,
      pageSize,
      total: Number(count.total),
      items: rows.map((row) => JSON.parse(row.summary_json) as InspectionSummary),
    };
  }

  async report(id: string, db = this.database.db): Promise<ConfigurationReport> {
    const row = await db
      .selectFrom('configuration_inspections')
      .select('report_json')
      .where('id', '=', id)
      .executeTakeFirst();
    if (!row) throw new NotFoundException('配置盘点不存在');
    return JSON.parse(row.report_json) as ConfigurationReport;
  }

  private async baseline(groupId: string, db: Kysely<Database>) {
    const row = await db
      .selectFrom('configuration_baselines')
      .select('baseline_json')
      .where('group_id', '=', groupId)
      .where('current_version', '=', 1)
      .executeTakeFirst();
    return row ? (JSON.parse(row.baseline_json) as ConfigurationBaseline) : null;
  }

  // A short database lock orders version confirmation and history updates on both supported databases.
  // SSH runs outside these transactions.
  private async lock(tx: Transaction<Database>) {
    await tx
      .updateTable('configuration_schedule_guard')
      .set({ id: 1 })
      .where('id', '=', 1)
      .execute();
  }

  async confirm(groupId: string, input: ConfirmBaselineInput, userId: string) {
    if (input.confirmed !== true) throw new BadRequestException('请显式确认保存基线');
    return this.database.db.transaction().execute(async (tx) => {
      await this.lock(tx);
      const report = await this.report(input.reportId, tx);
      if (report.groupId !== groupId) throw new BadRequestException('请选择本组的盘点记录');
      const current = await this.baseline(groupId, tx);
      if (
        input.expectedVersion !== (current?.version ?? 0) ||
        report.groupVersionAtSampling !== input.expectedVersion
      )
        throw new ConflictException('基线版本已变更，请重新盘点后确认');
      if (
        current &&
        input.intervalMinutes !== undefined &&
        input.intervalMinutes !== current.intervalMinutes
      )
        throw new ConflictException('请在采样周期设置中修改定时盘点');
      const member = await tx
        .selectFrom('server_group_members as m')
        .innerJoin('servers as s', 's.id', 'm.server_id')
        .innerJoin('server_groups as g', 'g.id', 'm.group_id')
        .select('g.name')
        .where('m.group_id', '=', groupId)
        .where('m.server_id', '=', input.referenceServerId)
        .where('s.is_active', '=', 1)
        .executeTakeFirst();
      if (!member) throw new ConflictException('参考服务器已移出分组或不可用');
      const reference = report.hosts.find((h) => h.serverId === input.referenceServerId);
      const values: ConfigurationFacts = {};
      for (const field of input.fields) {
        const fact = reference?.fields.find((f) => f.key === field)?.actual;
        if (fact == null) throw new BadRequestException('参考服务器在本次盘点没有完整的所选字段');
        values[field] = fact;
      }
      const confirmedAt = Date.now();
      const baseline: ConfigurationBaseline = {
        groupId,
        groupName: member.name,
        version: input.expectedVersion + 1,
        fields: input.fields,
        values,
        referenceServerId: input.referenceServerId,
        referenceServerName: reference!.name,
        reportId: report.id,
        confirmedAt,
        intervalMinutes: current ? current.intervalMinutes : (input.intervalMinutes ?? null),
      };
      if (current)
        await tx
          .updateTable('configuration_baselines')
          .set({ current_version: 0, next_at: null })
          .where('group_id', '=', groupId)
          .where('version', '=', current.version)
          .execute();
      await tx
        .insertInto('configuration_baselines')
        .values({
          group_id: groupId,
          version: baseline.version,
          current_version: 1,
          baseline_json: JSON.stringify(baseline),
          interval_minutes: baseline.intervalMinutes,
          next_at: baseline.intervalMinutes
            ? confirmedAt + baseline.intervalMinutes * 60_000
            : null,
        })
        .execute();
      await this.audit.record(
        userId,
        'configuration.baseline.confirm',
        'server-group',
        groupId,
        { version: baseline.version, reportId: report.id, referenceServerId: reference!.serverId },
        tx,
      );
      return baseline;
    });
  }

  async schedule(groupId: string, input: UpdateInspectionScheduleInput, userId: string) {
    return this.database.db.transaction().execute(async (tx) => {
      await this.lock(tx);
      const current = await this.baseline(groupId, tx);
      if (!current) throw new NotFoundException('该分组尚无已确认基线');
      if (
        current.version !== input.expectedVersion ||
        current.intervalMinutes !== input.expectedIntervalMinutes
      )
        throw new ConflictException('基线或采样周期已变更，请刷新后重试');
      if (current.intervalMinutes === input.intervalMinutes) return current;
      const updated = { ...current, intervalMinutes: input.intervalMinutes };
      await tx
        .updateTable('configuration_baselines')
        .set({
          baseline_json: JSON.stringify(updated),
          interval_minutes: input.intervalMinutes,
          next_at:
            input.intervalMinutes === null ? null : Date.now() + input.intervalMinutes * 60_000,
        })
        .where('group_id', '=', groupId)
        .where('version', '=', current.version)
        .execute();
      await this.audit.record(
        userId,
        'configuration.baseline.schedule',
        'server-group',
        groupId,
        { intervalMinutes: input.intervalMinutes, version: updated.version },
        tx,
      );
      return updated;
    });
  }

  private async resolve(input: InspectionInput) {
    if (Boolean(input.groupId) === Boolean(input.serverIds))
      throw new BadRequestException('请选择一个分组或手动选择服务器');
    const group = input.groupId
      ? await this.database.db
          .selectFrom('server_groups')
          .select(['id', 'name'])
          .where('id', '=', input.groupId)
          .executeTakeFirst()
      : null;
    if (input.groupId && !group) throw new NotFoundException('服务器分组不存在');
    const requested = input.serverIds?.map((id) => id.toLowerCase());
    if (
      requested &&
      (requested.length < 2 ||
        requested.length > 100 ||
        new Set(requested).size !== requested.length)
    )
      throw new BadRequestException('请明确选择 2–100 台不同的服务器');
    const query = this.database.db
      .selectFrom('servers as s')
      .leftJoin('credentials as c', (join) =>
        join
          .onRef('c.id', '=', 's.credential_id')
          .on('c.status', '=', 'ACTIVE')
          .on('c.type', 'in', ['SSH_KEY', 'SSH_PASSWORD']),
      )
      .select([
        's.id',
        's.name',
        's.host',
        's.port',
        's.username',
        'c.id as credentialId',
        'c.nonce as credentialNonce',
        's.host_key_fingerprint as hostKeyFingerprint',
        's.automatic_execution_credential_nonce as allowedNonce',
      ])
      .where('s.is_active', '=', 1);
    const rows = group
      ? await query
          .innerJoin('server_group_members as m', 'm.server_id', 's.id')
          .where('m.group_id', '=', group.id)
          .orderBy('m.sort_order')
          .orderBy('m.created_at')
          .orderBy('s.id')
          .limit(101)
          .execute()
      : await query.where('s.id', 'in', requested!).execute();
    if (rows.length > 100) throw new BadRequestException('单次最多盘点 100 台服务器');
    if (requested && rows.length !== requested.length)
      throw new BadRequestException('部分服务器不存在或已停用，请重新选择');
    const byId = new Map(rows.map((r) => [r.id, r]));
    return {
      group: group ?? null,
      rows: requested ? requested.map((id) => byId.get(id)!) : rows,
      baseline: group ? await this.baseline(group.id, this.database.db) : null,
    };
  }

  async inspect(input: InspectionInput, userId: string): Promise<ConfigurationReport> {
    const report = await this.collect(input, userId, this.collector.cycle());
    if (!report) throw new ConflictException('盘点已失效，请重试');
    return report;
  }

  private async collect(
    input: InspectionInput,
    userId: string | null,
    cycle: ConfigurationCycle,
    due?: Due,
  ) {
    const { group, rows, baseline } = await this.resolve(input);
    if (due && baseline?.version !== due.version) return null;
    if (!rows.length && !due) throw new BadRequestException('该分组没有启用的服务器');
    const approved = !input.referenceServerId && baseline ? baseline : null;
    const referenceId =
      input.referenceServerId?.toLowerCase() ?? approved?.referenceServerId ?? rows[0]?.id ?? null;
    const reference = rows.find((row) => row.id === referenceId);
    if (!approved && !reference) throw new BadRequestException('参考机必须在所选服务器中');
    const fields = input.fields ?? approved?.fields ?? allFields;
    if (approved && fields.some((key) => !approved.fields.includes(key)))
      throw new BadRequestException('已确认基线不包含所选字段');
    const targets: SshTarget[] = [];
    for (const row of rows) {
      if (!row.credentialId || !row.credentialNonce || !row.hostKeyFingerprint) continue;
      if (due && row.allowedNonce !== row.credentialNonce) continue;
      targets.push({
        id: row.id,
        name: row.name,
        host: row.host,
        port: row.port,
        username: row.username,
        credentialId: row.credentialId,
        credentialNonce: row.credentialNonce,
        hostKeyFingerprint: row.hostKeyFingerprint,
      });
    }
    const results = await this.collector.collect(targets, cycle, { automatic: Boolean(due) });
    const byId = new Map(results.map((sample) => [sample.serverId, sample]));
    const samples: ConfigurationSample[] = rows.map((row) => {
      const sample = byId.get(row.id);
      if (sample) return sample;
      return {
        serverId: row.id,
        serverName: row.name,
        sampledAt: Date.now(),
        status: 'UNAVAILABLE',
        facts: {},
      };
    });
    const sourceFacts = approved?.values ?? byId.get(referenceId ?? '')?.facts ?? {};
    const values: ConfigurationFacts = {};
    for (const field of fields)
      if (sourceFacts[field] !== undefined) values[field] = sourceFacts[field];
    const scope = group?.id ?? 'manual';
    // Live reference values may change while its server ID stays the same.
    const referenceKey = approved
      ? 'baseline:' + approved.version
      : createHash('sha256')
          .update(JSON.stringify([referenceId, allFields.map((key) => values[key] ?? null)]))
          .digest('hex');
    return this.database.db.transaction().execute(async (tx) => {
      await this.lock(tx);
      if (due && !(await this.finishDue(tx, due))) return null;
      const { hosts, counts } = await recordConfigurationSamples(
        tx,
        scope,
        referenceKey,
        fields,
        values,
        samples,
      );
      const summary: InspectionSummary = {
        id: randomUUID(),
        groupId: group?.id ?? null,
        groupName: group?.name ?? null,
        createdAt: Date.now(),
        source: due ? 'SCHEDULED' : 'MANUAL',
        baselineVersion: approved?.version ?? null,
        referenceServerId: referenceId,
        referenceServerName: approved?.referenceServerName ?? reference?.name ?? null,
        counts,
      };
      const report: ConfigurationReport = {
        ...summary,
        fields,
        values,
        hosts,
        groupVersionAtSampling: baseline?.version ?? 0,
      };
      await tx
        .insertInto('configuration_inspections')
        .values({
          id: report.id,
          group_id: report.groupId,
          created_at: report.createdAt,
          summary_json: JSON.stringify(summary),
          report_json: JSON.stringify(report),
        })
        .execute();
      if (!due)
        await this.audit.record(
          userId,
          'configuration.inspection.create',
          'configuration-inspection',
          report.id,
          { groupId: report.groupId, serverCount: hosts.length, ...counts },
          tx,
        );
      return report;
    });
  }

  private async finishDue(tx: Transaction<Database>, due: Due) {
    const lease = await tx
      .selectFrom('configuration_schedule_guard')
      .select('id')
      .where('id', '=', 1)
      .where('owner', '=', due.owner)
      .where('expires_at', '>', Date.now())
      .executeTakeFirst();
    if (!lease) return false;
    const interval = due.intervalMinutes * 60_000;
    const elapsed = Math.max(Date.now(), due.tickAt) - due.nextAt;
    const nextAt = due.nextAt + (Math.max(0, Math.floor(elapsed / interval)) + 1) * interval;
    const result = await tx
      .updateTable('configuration_baselines')
      .set({ next_at: nextAt })
      .where('group_id', '=', due.groupId)
      .where('version', '=', due.version)
      .where('current_version', '=', 1)
      .where('next_at', '=', due.nextAt)
      .executeTakeFirst();
    return result.numUpdatedRows === 1n;
  }

  async runDue(cycle: ConfigurationCycle, now: number) {
    const db = this.database.db;
    const query = db
      .selectFrom('configuration_baselines')
      .where('current_version', '=', 1)
      .where('next_at', '<=', now);
    if (!(await query.select('group_id').limit(1).executeTakeFirst())) return;
    const owner = randomUUID();
    const claim = await db
      .updateTable('configuration_schedule_guard')
      .set({ owner, expires_at: Date.now() + guardLifetime })
      .where('id', '=', 1)
      .where('expires_at', '<=', Date.now())
      .executeTakeFirst();
    if (claim.numUpdatedRows !== 1n) return;
    let stopped = false;
    const heartbeat = setInterval(() => {
      void db
        .updateTable('configuration_schedule_guard')
        .set({ expires_at: Date.now() + guardLifetime })
        .where('id', '=', 1)
        .where('owner', '=', owner)
        .where('expires_at', '>', Date.now())
        .executeTakeFirst()
        .then((r) => {
          if (r.numUpdatedRows !== 1n) stopped = true;
        })
        .catch(() => {
          stopped = true;
        });
    }, guardLifetime / 3);
    heartbeat.unref();
    try {
      let after = '';
      while (!stopped && !this.collector.shuttingDown) {
        const due = await query
          .select(['group_id', 'version', 'next_at', 'interval_minutes'])
          .where('group_id', '>', after)
          .orderBy('group_id')
          .limit(20)
          .execute();
        if (!due.length) break;
        for (const row of due) {
          if (stopped || this.collector.shuttingDown) break;
          after = row.group_id;
          if (row.interval_minutes == null || row.next_at == null) continue;
          try {
            await this.collect({ groupId: row.group_id }, null, cycle, {
              groupId: row.group_id,
              version: row.version,
              intervalMinutes: row.interval_minutes,
              nextAt: row.next_at,
              tickAt: now,
              owner,
            });
          } catch {
            // A concurrently deleted group or failed transaction must not starve the rest of the cycle.
            this.logger.warn('配置盘点未完成，分组 ' + row.group_id + ' 将在后续周期重试');
          }
        }
      }
    } finally {
      clearInterval(heartbeat);
      await db
        .updateTable('configuration_schedule_guard')
        .set({ owner: null, expires_at: 0 })
        .where('id', '=', 1)
        .where('owner', '=', owner)
        .execute();
    }
  }
}
