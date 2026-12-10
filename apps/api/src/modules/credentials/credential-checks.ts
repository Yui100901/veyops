import { ConflictException, Injectable } from '@nestjs/common';
import { ModuleRef } from '@nestjs/core';
import { createHash } from 'node:crypto';
import { DatabaseService } from '../../core/database/database.service';
import { AuditService } from '../audit/audit.service';
import { lockProjectGraph, operationProjectId } from '../projects/project-guards';

export type CheckKind = 'server' | 'repo' | 'registry';
@Injectable()
export class CredentialChecks {
  constructor(
    private readonly database: DatabaseService,
    private readonly modules: ModuleRef,
    private readonly audit: AuditService,
  ) {}
  private async binding(id: string, kind: CheckKind, target: string, db = this.database.db) {
    const cred = await db
      .selectFrom('credentials')
      .select('nonce')
      .where('id', '=', id)
      .where('type', '!=', 'ENVIRONMENT_VARIABLE')
      .where('status', '=', 'ACTIVE')
      .executeTakeFirst();
    if (!cred) return null;
    const row =
      kind === 'server'
        ? await db
            .selectFrom('servers')
            .select(['host', 'port', 'username', 'host_key_fingerprint'])
            .where('id', '=', target)
            .where('is_active', '=', 1)
            .where('credential_id', '=', id)
            .executeTakeFirst()
        : kind === 'registry'
          ? await db
              .selectFrom('registries')
              .select('registry_url')
              .where('id', '=', target)
              .where('credential_id', '=', id)
              .executeTakeFirst()
          : await db
              .selectFrom('repositories as r')
              .innerJoin('projects as p', 'p.id', 'r.project_id')
              .select(['r.clone_url', 'r.project_id'])
              .where('r.id', '=', target)
              .where('r.credential_id', '=', id)
              .where('r.archived_at', 'is', null)
              .where('p.deleted_at', 'is', null)
              .where('p.id', '!=', operationProjectId)
              .executeTakeFirst();
    if (!row) return null;
    return {
      stamp: createHash('sha256')
        .update(JSON.stringify([cred.nonce, row]))
        .digest('hex'),
      project: 'project_id' in row ? row.project_id : undefined,
    };
  }
  async verify(id: string, kind: CheckKind, target: string, user: string) {
    const before = await this.binding(id, kind, target);
    if (!before) throw new ConflictException('凭据绑定已变化或已停用');
    let status = 'FAILED';
    try {
      if (kind === 'server') {
        const { ServersService } = await import('../servers/servers.service.js');
        await this.modules.get(ServersService, { strict: false }).test(target, user);
        status = 'VERIFIED';
      } else if (kind === 'registry') {
        const { RegistriesService } = await import('../registries/registries.service.js');
        const result = await this.modules
          .get(RegistriesService, { strict: false })
          .test(target, user);
        status = result.success ? (result.authenticated ? 'VERIFIED' : 'UNCONFIRMED') : 'FAILED';
      } else {
        const { RepositoryMetadataService } =
          await import('../projects/repository-metadata.service.js');
        await this.modules
          .get(RepositoryMetadataService, { strict: false })
          .connection(before.project!, target);
        status = 'ACCESSIBLE';
      }
    } catch {
      status = 'FAILED';
    }
    const checkedAt = Date.now(),
      key = kind + '/' + target;
    await this.database.db.transaction().execute(async (tx) => {
      await lockProjectGraph(tx);
      if ((await this.binding(id, kind, target, tx))?.stamp !== before.stamp)
        throw new ConflictException('验证期间配置已变化，请重新核对');
      await tx
        .insertInto('credential_usage_checks')
        .values({
          credential_id: id,
          consumer: key,
          stamp: before.stamp,
          status,
          checked_at: checkedAt,
        })
        .onConflict((c) =>
          c
            .columns(['credential_id', 'consumer'])
            .doUpdateSet({ stamp: before.stamp, status, checked_at: checkedAt }),
        )
        .execute();
      await this.audit.record(
        user,
        'credential.usage.check',
        'credential',
        id,
        { kind, target, status },
        tx,
      );
    });
    return { status, checkedAt };
  }
  async recent(id: string, keys: string[]) {
    if (!keys.length) return {};
    const rows = await this.database.db
      .selectFrom('credential_usage_checks')
      .selectAll()
      .where('credential_id', '=', id)
      .where('consumer', 'in', keys)
      .execute();
    const result: Record<string, { status: string; checkedAt: number }> = {};
    for (const r of rows) {
      const [kind, target] = r.consumer.split('/');
      if ((await this.binding(id, kind as CheckKind, target))?.stamp === r.stamp)
        result[r.consumer] = { status: r.status, checkedAt: r.checked_at };
    }
    return result;
  }
}
