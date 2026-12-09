import { BadRequestException, ConflictException } from '@nestjs/common';
import type { Kysely } from 'kysely';
import type { Database } from '../../core/database/schema';

export interface BuildArgRef {
  name: string;
  environmentSetId: string;
  key: string;
}
export interface BuildArgPin extends BuildArgRef {
  revision: number;
}
export interface BuildArgChange {
  name: string;
  kind: 'ADDED' | 'CHANGED' | 'REMOVED';
}

export async function resolveBuildArgs(
  db: Kysely<Database>,
  projectId: string,
  refs: BuildArgRef[],
): Promise<{ pins: BuildArgPin[]; values: Record<string, string> }> {
  const values: Record<string, string> = Object.create(null);
  if (!refs.length) return { pins: [], values };
  if (new Set(refs.map((ref) => ref.name)).size !== refs.length)
    throw new BadRequestException('Docker 构建参数名称不能重复');

  // Obtain each public value and its collection revision from one database snapshot.
  // Credential-backed variables have no usable value on this path.
  const rows = await db
    .selectFrom('project_environment_sets as s')
    .innerJoin('projects as p', 'p.id', 's.project_id')
    .innerJoin('project_environment_set_variables as v', 'v.environment_set_id', 's.id')
    .select(['s.id', 's.revision', 'v.key', 'v.is_secret', 'v.credential_id'])
    .select((eb) =>
      eb
        .case()
        .when(eb.and([eb('v.is_secret', '=', 0), eb('v.credential_id', 'is', null)]))
        .then(eb.ref('v.value_text'))
        .else(null)
        .end()
        .as('publicValue'),
    )
    .where('p.deleted_at', 'is', null)
    .where('s.project_id', '=', projectId)
    .where('s.archived_at', 'is', null)
    .where((eb) =>
      eb.or(
        refs.map((ref) =>
          eb.and([eb('s.id', '=', ref.environmentSetId), eb('v.key', '=', ref.key)]),
        ),
      ),
    )
    .execute();
  const pins = refs.map(({ name, environmentSetId, key }) => {
    const row = rows.find((item) => item.id === environmentSetId && item.key === key);
    if (!row)
      throw new ConflictException(`构建参数 ${name} 的变量来源不存在或无权读取，请重新选择`);
    if (row.is_secret || row.credential_id)
      throw new ConflictException(`构建参数 ${name} 引用敏感变量，不能通过 Docker ARG 传入`);
    if (row.publicValue === null || row.publicValue.includes('\0'))
      throw new ConflictException(`构建参数 ${name} 的变量值无效，请核对来源`);
    values[name] = row.publicValue;
    return { name, environmentSetId, key, revision: row.revision };
  });
  return { pins, values };
}

export function buildArgChanges(oldPins: BuildArgPin[], pins: BuildArgPin[]): BuildArgChange[] {
  const changes: BuildArgChange[] = [];
  for (const pin of pins) {
    const previous = oldPins.find((item) => item.name === pin.name);
    if (!previous) changes.push({ name: pin.name, kind: 'ADDED' });
    else if (
      previous.environmentSetId !== pin.environmentSetId ||
      previous.key !== pin.key ||
      previous.revision !== pin.revision
    )
      changes.push({ name: pin.name, kind: 'CHANGED' });
  }
  for (const previous of oldPins)
    if (!pins.some((pin) => pin.name === previous.name))
      changes.push({ name: previous.name, kind: 'REMOVED' });
  return changes;
}

export async function confirmedBuildArgValues(
  db: Kysely<Database>,
  projectId: string,
  pins: BuildArgPin[],
) {
  const current = await resolveBuildArgs(db, projectId, pins);
  const changed = buildArgChanges(pins, current.pins);
  if (changed.length)
    throw new ConflictException(
      '构建参数来源已变化，请重新预览：' + changed.map((item) => item.name).join('、'),
    );
  return current.values;
}
