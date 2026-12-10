import {
  BadRequestException,
  ConflictException,
  Injectable,
  ServiceUnavailableException,
  type OnModuleDestroy,
} from '@nestjs/common';
import { randomUUID } from 'node:crypto';
import { DatabaseService } from '../../core/database/database.service';
import { AddressProbesService, authorizedTarget, sameTarget } from './address-probes.service';
import { AddressProbeTransport } from './address-probe-transport.service';
import { newTrace } from './diagnostic-trace';
import { observation, probeUrl } from './address-probe-http';
import type { SshTarget } from '../../infrastructure/ssh/ssh.service';

interface Selection {
  manager: boolean;
  serverIds: string[];
  url: string;
  revision: number;
}
const deadline = 120000;
@Injectable()
export class AddressDiagnostics implements OnModuleDestroy {
  private readonly stop = new AbortController();
  private readonly running = new Set<Promise<void>>();
  constructor(
    private readonly database: DatabaseService,
    private readonly probes: AddressProbesService,
    private readonly transport: AddressProbeTransport,
  ) {}
  async onModuleDestroy() {
    this.stop.abort();
    await Promise.allSettled(this.running);
  }
  async start(id: string, input: Selection) {
    const reportId = randomUUID();
    const created = Date.now();
    const db = this.database.db;
    const locations: (SshTarget | null)[] = input.manager ? [null] : [];
    const config = await this.probes.get(id);
    if (input.url !== config.url || input.revision !== config.revision)
      throw new ConflictException('地址已更新，请刷新后重新诊断');
    if (!probeUrl(config.url)) throw new BadRequestException('该地址不符合探测策略');
    for (const serverId of new Set(input.serverIds)) {
      const host = await authorizedTarget(db, serverId);
      if (!host) throw new BadRequestException('所选位置已停用或尚未授权');
      locations.push(host);
    }
    if (!locations.length) throw new BadRequestException('请选择至少一个位置');
    await db.transaction().execute(async (tx) => {
      await tx.updateTable('address_probe_guard').set({ id: 1 }).where('id', '=', 1).execute();
      const current = await this.probes.diagnosticAddress(tx, id, true);
      if (current?.url !== input.url || current.revision !== input.revision)
        throw new ConflictException('地址已更新，请刷新后重新诊断');
      const active = await tx
        .selectFrom('address_diagnostic_rows')
        .select('report_id')
        .distinct()
        .where('result_json', 'is', null)
        .where('created_at', '>', created - deadline)
        .limit(2)
        .execute();
      if (active.length >= 2) throw new ServiceUnavailableException('正在进行其他诊断，请稍后再试');
      await tx
        .deleteFrom('address_diagnostic_rows')
        .where('created_at', '<', created - 30 * 86400000)
        .execute();
      await tx
        .insertInto('address_diagnostic_rows')
        .values(
          locations.map((t) => ({
            report_id: reportId,
            address_id: id,
            created_at: created,
            url: config.url,
            revision: config.revision,
            location: t?.id ?? 'manager',
            name: t?.name ?? '管理端',
            checked_at: null,
            result_json: null,
          })),
        )
        .execute();
    });
    const queue = [...locations];
    const worker = async () => {
      while (queue.length && !this.stop.signal.aborted && Date.now() - created < deadline) {
        const target = queue.shift()!;
        const trace = newTrace();
        let result = observation('UNKNOWN', 'LOCATION');
        try {
          const latest = await this.probes.get(id);
          if (latest.url !== config.url || latest.revision !== config.revision)
            result = observation('UNKNOWN', 'POLICY');
          else if (!target || sameTarget(target, await authorizedTarget(db, target.id))) {
            result = await this.transport.check(
              {
                addressId: id,
                revision: config.revision,
                url: config.url,
                lease: reportId,
                serverId: target?.id ?? null,
                target,
              },
              this.stop.signal,
              trace,
            );
          }
        } catch {
          result = observation('UNKNOWN', 'LOCATION');
        }
        await db.transaction().execute(async (tx) => {
          const current = await this.probes.diagnosticAddress(tx, id);
          if (!current) return;
          const stale = current.url !== config.url || current.revision !== config.revision;
          const changedHost =
            !stale && target && !sameTarget(target, await authorizedTarget(tx, target.id));
          const receipt = stale
            ? { discarded: true }
            : changedHost
              ? { ...observation('UNKNOWN', 'LOCATION'), ...newTrace() }
              : { ...result, ...trace };
          await tx
            .updateTable('address_diagnostic_rows')
            .set({ checked_at: Date.now(), result_json: JSON.stringify(receipt) })
            .where('report_id', '=', reportId)
            .where('address_id', '=', id)
            .where('revision', '=', config.revision)
            .where('url', '=', config.url)
            .where('location', '=', target?.id ?? 'manager')
            .where('result_json', 'is', null)
            .execute();
        });
      }
    };
    const work = Promise.allSettled(Array.from({ length: Math.min(4, queue.length) }, worker)).then(
      () => undefined,
    );
    this.running.add(work);
    void work.finally(() => this.running.delete(work));
    return { reportId };
  }
  async history(id: string, page: number) {
    await this.probes.get(id);
    const db = this.database.db;
    const reports = await db
      .selectFrom('address_diagnostic_rows')
      .select(['report_id', 'created_at'])
      .distinct()
      .where('address_id', '=', id)
      .orderBy('created_at', 'desc')
      .orderBy('report_id', 'desc')
      .limit(10)
      .offset((page - 1) * 10)
      .execute();
    if (!reports.length) return [];
    const rows = await db
      .selectFrom('address_diagnostic_rows')
      .selectAll()
      .where(
        'report_id',
        'in',
        reports.map((r) => r.report_id),
      )
      .orderBy('name')
      .execute();
    return reports.flatMap((r) => {
      const members = rows.filter((x) => x.report_id === r.report_id);
      if (!members.length) return [];
      return {
        id: r.report_id,
        createdAt: r.created_at,
        url: members[0].url,
        revision: members[0].revision,
        locations: members.map((x) => {
          const receipt = x.result_json ? JSON.parse(x.result_json) : null;
          return {
            id: x.location,
            name: x.name,
            checkedAt: x.checked_at,
            interrupted: !x.result_json && Date.now() - x.created_at >= deadline,
            result: receipt?.discarded ? null : receipt,
            discarded: receipt?.discarded === true,
          };
        }),
      };
    });
  }
}
