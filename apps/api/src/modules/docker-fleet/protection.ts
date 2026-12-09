import { Injectable } from '@nestjs/common';
import { DatabaseService } from '../../core/database/database.service';
import { ImageInventoryService } from '../images/image-inventory.service';
import type { FleetResource } from '../../infrastructure/docker/fleet-inventory';
@Injectable()
export class FleetProtection {
  constructor(
    private readonly db: DatabaseService,
    private readonly images: ImageInventoryService,
  ) {}
  async annotate(server: string, rows: FleetResource[], artifacts?: Map<string, string[]>) {
    if (!rows.length) return rows;
    const engine = rows[0].engine,
      store = this.db.db;
    const [ids, pins, packages, transfers, recreations] = await Promise.all([
      artifacts ? artifacts.keys() : this.images.protectedIds(server),
      store
        .selectFrom('docker_fleet_pins')
        .select(['kind', 'name'])
        .where('engine_id', '=', engine)
        .execute(),
      store
        .selectFrom('docker_app_packages')
        .select(['name', 'summary_json'])
        .limit(2001)
        .execute(),
      store
        .selectFrom('docker_app_transfers as p')
        .innerJoin('tasks as t', 't.id', 'p.task_id')
        .select(['p.kind', 'p.request_json', 'p.package_id', 't.status'])
        .where('p.engine_id', '=', engine)
        .where('t.status', 'in', ['RUNNING', 'PENDING', 'CANCEL_REQUESTED', 'NEEDS_ATTENTION'])
        .limit(501)
        .execute(),
      store
        .selectFrom('container_recreations')
        .select('summary_json')
        .where('engine_id', '=', engine)
        .where('status', 'in', ['RUNNING', 'RESTORING', 'NEEDS_RECOVERY'])
        .limit(501)
        .execute(),
    ]);
    const reasons = new Map<string, Set<string>>();
    const add = (kind: string, name: string, why: string) => {
      const k = kind + ' ' + name;
      const r = reasons.get(k) ?? new Set<string>();
      r.add(why);
      reasons.set(k, r);
    };
    for (const id of ids) {
      for (const reason of artifacts?.get(id) ?? ['历史产物或保留策略']) add('image', id, reason);
    }
    for (const p of pins) add(p.kind, p.name, '人工保护');
    for (const p of packages) {
      const m = JSON.parse(p.summary_json);
      if (m.engine !== engine) continue;
      for (const i of m.images) add('image', i.id, '应用备份 ' + p.name);
      for (const v of m.volumes) add('volume', v.name, '应用备份 ' + p.name);
    }
    for (const p of transfers) {
      const m = JSON.parse(p.request_json);
      for (const v of m.options.volumes ?? Object.values(m.options.volumeMap ?? {}))
        add('volume', v, '迁移任务');
    }
    for (const p of recreations) {
      const s = JSON.parse(p.summary_json);
      add('image', s.targetImage, '容器重建恢复点');
      add('image', s.originalImage, '容器重建恢复点');
    }
    const unknown = packages.length > 2000 || transfers.length > 500 || recreations.length > 500;
    return rows.map((r) => {
      const refs = [
        ...r.refs,
        ...(reasons.get(r.kind + ' ' + r.name) ?? []),
        ...(unknown ? ['平台引用超过读取预算'] : []),
      ];
      return { ...r, refs, releasable: refs.length ? null : r.releasable };
    });
  }
}
