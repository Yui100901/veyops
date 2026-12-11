import { BadRequestException, ConflictException } from '@nestjs/common';
import type { Kysely } from 'kysely';
import type { Database } from '../../core/database/schema';
import type { SshTarget } from '../../infrastructure/ssh/ssh.service';

export async function sshExecutionTargets(db: Kysely<Database>, distinct: string[]) {
  if (!distinct.length) return [];
  if (distinct.length > 100) throw new BadRequestException('单次最多操作100台服务器');
  const targets = await db
    .selectFrom('servers as s')
    .leftJoin('credentials as c', 'c.id', 's.credential_id')
    .select([
      's.id',
      's.name',
      's.host',
      's.port',
      's.username',
      's.docker_socket_path',
      's.credential_id',
      's.host_key_fingerprint',
      'c.nonce',
      'c.status as credential_status',
      'c.type as credential_type',
    ])
    .where('s.is_active', '=', 1)
    .where('s.id', 'in', distinct)
    .execute();
  if (targets.length !== distinct.length)
    throw new BadRequestException('部分目标不可用，已拒绝整个批量操作');
  for (const target of targets) {
    if (
      !target.credential_id ||
      !target.host_key_fingerprint ||
      !target.nonce ||
      target.credential_status !== 'ACTIVE' ||
      !['SSH_PASSWORD', 'SSH_KEY'].includes(target.credential_type ?? '')
    )
      throw new BadRequestException(`请先为服务器 ${target.name} 配置 SSH 凭据和已确认的主机指纹`);
  }
  // Keep the selection order instead of relying on an IN query's unspecified ordering.
  const byId = new Map(targets.map((target) => [target.id, target]));
  return distinct.map((id): SshTarget => {
    const target = byId.get(id)!;
    return {
      id,
      name: target.name,
      host: target.host,
      port: target.port,
      username: target.username,
      dockerSocketPath: target.docker_socket_path,
      credentialId: target.credential_id,
      hostKeyFingerprint: target.host_key_fingerprint,
      credentialNonce: target.nonce!,
    };
  });
}

/** Revalidate the identity captured by the preview inside its task insertion transaction. */
export async function confirmSshTargetIdentities(
  db: Kysely<Database>,
  targets: readonly SshTarget[],
) {
  const expected = targets.filter((target) => target.credentialNonce);
  if (!expected.length) return;
  const current = await sshExecutionTargets(
    db,
    expected.map((target) => target.id),
  ).catch((error: unknown) => {
    if (error instanceof BadRequestException)
      throw new ConflictException('执行目标或 SSH 授权已变化，请重新预览');
    throw error;
  });
  if (
    expected.some((target, index) => {
      const live = current[index]!;
      return (
        target.host !== live.host ||
        target.port !== live.port ||
        target.username !== live.username ||
        target.hostKeyFingerprint !== live.hostKeyFingerprint ||
        target.dockerSocketPath !== live.dockerSocketPath ||
        target.credentialId !== live.credentialId ||
        target.credentialNonce !== live.credentialNonce
      );
    })
  )
    throw new ConflictException('执行目标或 SSH 授权已变化，请重新预览');
}
