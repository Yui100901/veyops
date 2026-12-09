import { ConflictException, NotFoundException } from '@nestjs/common';
import type { Kysely } from 'kysely';
import type { Database } from '../../core/database/schema';
import type { Role } from '../auth/auth.decorators';
export function sourceRows(db: Kysely<Database>) {
  return db
    .selectFrom('git_sources as s')
    .leftJoin('credentials as c', 'c.id', 's.credential_id')
    .selectAll('s')
    .select(['c.nonce as nonce', 'c.status as credentialStatus']);
}
type Source = Awaited<ReturnType<ReturnType<typeof sourceRows>['executeTakeFirstOrThrow']>>;
export function sourceState(s: Source) {
  if (!s.enabled) return 'DISABLED';
  if (s.credential_id && s.credentialStatus !== 'ACTIVE') return 'DENIED';
  if (s.state === 'READY' && s.cache_nonce !== s.nonce) return 'NEW';
  if (s.state === 'SYNCING' && (s.started_at ?? 0) < Date.now() - 150000) return 'PARTIAL';
  return s.state;
}
export async function readableSource(db: Kysely<Database>, id: string) {
  const row = await sourceRows(db).where('s.id', '=', id).executeTakeFirst();
  if (!row || !row.enabled) throw new NotFoundException('Git 来源不可用');
  const state = sourceState(row);
  if (state !== 'READY')
    throw new ConflictException(
      state === 'DENIED' ? 'Git 来源凭据已失效或无权访问' : '仓库摘要尚未就绪，请管理员刷新来源',
    );
  return row;
}
// Repeat permission and cache-generation checks in the SELECT that returns summaries.
export function visibleRepos(db: Kysely<Database>, sourceId: string, role: Role) {
  return db
    .selectFrom('git_source_repos as r')
    .innerJoin('git_sources as s', 's.id', 'r.source_id')
    .leftJoin('credentials as c', 'c.id', 's.credential_id')
    .selectAll('r')
    .where('s.id', '=', sourceId)
    .where('s.enabled', '=', 1)
    .where('s.state', '=', 'READY')
    .where((eb) =>
      eb.or([
        eb('s.credential_id', 'is', null),
        eb.and([eb('c.status', '=', 'ACTIVE'), eb('s.cache_nonce', '=', eb.ref('c.nonce'))]),
      ]),
    )
    .$if(role !== 'ADMIN', (q) =>
      q.where((eb) => eb.or([eb('r.visibility', '=', 'public'), eb('s.share_private', '=', 1)])),
    );
}
