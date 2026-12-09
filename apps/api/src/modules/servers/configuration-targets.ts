import { BadRequestException, NotFoundException } from '@nestjs/common';
import type { Kysely } from 'kysely';
import type { Database } from '../../core/database/schema';

export async function configurationTargets(
  db: Kysely<Database>,
  input: { groupId?: string; serverIds?: string[] },
  minimum: number,
) {
  if (Boolean(input.groupId) === Boolean(input.serverIds))
    throw new BadRequestException('请选择一个分组或手动选择服务器');
  const group = input.groupId
    ? await db
        .selectFrom('server_groups')
        .select(['id', 'name'])
        .where('id', '=', input.groupId)
        .executeTakeFirst()
    : null;
  if (input.groupId && !group) throw new NotFoundException('服务器分组不存在');
  const requested = input.serverIds?.map((id) => id.toLowerCase());
  if (
    requested &&
    (requested.length < minimum ||
      requested.length > 100 ||
      new Set(requested).size !== requested.length)
  )
    throw new BadRequestException(`请明确选择 ${minimum}–100 台不同的服务器`);
  const query = db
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
      's.docker_socket_path as dockerSocketPath',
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
  };
}
