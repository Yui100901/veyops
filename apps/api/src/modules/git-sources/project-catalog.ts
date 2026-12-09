import { BadRequestException, ConflictException } from '@nestjs/common';
import { Type } from 'class-transformer';
import {
  ArrayMaxSize,
  ArrayMinSize,
  IsArray,
  IsOptional,
  IsString,
  IsUUID,
  Matches,
  ValidateNested,
} from 'class-validator';
import { sql, type Kysely, type Selectable } from 'kysely';
import type { Database } from '../../core/database/schema';
import type { Role } from '../auth/auth.decorators';
import { requireProject } from '../projects/project-guards';
import { cloneKey, type Summary } from './provider';
import { readableSource, visibleRepos } from './catalog-access';

class Selection {
  @IsString() @Matches(/^\d{1,24}$/) remoteId!: string;
  @IsOptional() @IsUUID() existingRepositoryId?: string;
}
export class ImportSelection {
  @IsArray()
  @ArrayMinSize(1)
  @ArrayMaxSize(25)
  @ValidateNested({ each: true })
  @Type(() => Selection)
  selections!: Selection[];
  @IsOptional() @IsUUID() credentialId?: string | null;
}
type ProjectRepo = Pick<
  Selectable<Database['repositories']>,
  'id' | 'name' | 'git_instance' | 'git_remote_id' | 'clone_url'
>;
export function matches<T extends ProjectRepo>(rows: T[], instance: string, summary: Summary) {
  const bound = rows.find(
    (r) => r.git_instance === instance && r.git_remote_id === summary.remote_id,
  );
  const candidates = bound
    ? [bound]
    : rows.filter((r) => !r.git_remote_id && cloneKey(r.clone_url) === cloneKey(summary.clone_url));
  return { bound, candidates };
}
export function resolveSelection<T extends ProjectRepo>(
  match: ReturnType<typeof matches<T>>,
  requested?: string,
) {
  if (requested) {
    const repo = match.candidates.find((r) => r.id === requested);
    if (!repo) throw new ConflictException('项目仓库匹配结果已变化，请重新选择');
    return repo;
  }
  if (match.candidates.length > 1)
    throw new ConflictException('存在多个相同地址的项目仓库，请选择要关联的记录');
  return match.candidates[0];
}
export const activeRepos = (db: Kysely<Database>, projectId: string) =>
  db
    .selectFrom('repositories')
    .where('project_id', '=', projectId)
    .where('archived_at', 'is', null);
export async function catalogPage(
  db: Kysely<Database>,
  projectId: string,
  sourceId: string,
  role: Role,
  search: string,
  offset: number,
  ids?: string,
) {
  if (ids !== undefined && (typeof ids !== 'string' || !/^\d{1,24}(,\d{1,24}){0,24}$/.test(ids)))
    throw new BadRequestException('最多可核对 25 个仓库编号');
  const remoteIds = ids?.split(',') ?? [];
  if (
    !Number.isSafeInteger(offset) ||
    offset < 0 ||
    offset > 50000 ||
    typeof search !== 'string' ||
    search.length > 256
  )
    throw new BadRequestException('搜索或分页参数无效');
  await requireProject(db, projectId);
  const source = await readableSource(db, sourceId);
  const pattern = '%' + search.trim().toLowerCase().replace(/[!%_]/g, '!$&') + '%';
  const [rows, repos] = await Promise.all([
    visibleRepos(db, sourceId, role)
      .$if(remoteIds.length > 0, (query) => query.where('r.remote_id', 'in', remoteIds))
      .$if(!!search.trim(), (q) =>
        q.where(
          sql<boolean>`(lower(r.full_path) like ${pattern} escape '!' or lower(r.name) like ${pattern} escape '!')`,
        ),
      )
      .orderBy('r.full_path')
      .orderBy('r.remote_id')
      .offset(offset)
      .limit(51)
      .execute(),
    activeRepos(db, projectId)
      .select(['id', 'name', 'git_instance', 'git_remote_id', 'clone_url'])
      .execute(),
  ]);
  const current = await readableSource(db, sourceId);
  if (
    current.last_success !== source.last_success ||
    current.share_private !== source.share_private ||
    current.cache_nonce !== source.cache_nonce
  )
    throw new ConflictException('来源已刷新，请重新读取列表');
  return {
    next: rows.length > 50 ? offset + 50 : null,
    items: rows.slice(0, 50).map((row) => {
      const { bound, candidates } = matches(repos, source.instance, row);
      return {
        remoteId: row.remote_id,
        owner: row.owner,
        fullPath: row.full_path,
        name: row.name,
        description: row.description,
        webUrl: row.web_url,
        cloneUrl: row.clone_url,
        defaultBranch: row.default_branch,
        visibility: row.visibility,
        archived: !!row.archived,
        projectRepositoryId: bound?.id ?? (candidates.length === 1 ? candidates[0].id : null),
        candidates:
          candidates.length > 1 ? candidates.map((r) => ({ id: r.id, name: r.name })) : [],
      };
    }),
  };
}

export async function sourceNotices(db: Kysely<Database>, project: string) {
  const rows = await db
    .selectFrom('repositories as p')
    .leftJoin('git_sources as s', 's.id', 'p.git_source_id')
    .leftJoin('credentials as c', 'c.id', 's.credential_id')
    .leftJoin('git_source_repos as r', (join) =>
      join
        .onRef('r.source_id', '=', 'p.git_source_id')
        .onRef('r.remote_id', '=', 'p.git_remote_id'),
    )
    .select([
      'p.id',
      'p.clone_url',
      's.enabled',
      's.state',
      's.cache_nonce',
      's.credential_id',
      'c.nonce',
      'c.status',
      'r.clone_url as remoteUrl',
      'r.archived',
    ])
    .where('p.project_id', '=', project)
    .where('p.archived_at', 'is', null)
    .where('p.git_source_id', 'is not', null)
    .execute();
  return new Map(
    rows.map((row) => [
      row.id,
      !row.enabled
        ? 'Git 来源已停用，请核对仓库'
        : row.state !== 'READY' ||
            (row.credential_id && (row.status !== 'ACTIVE' || row.cache_nonce !== row.nonce))
          ? '来源摘要待核对'
          : !row.remoteUrl
            ? '远端仓库已移除或授权已收回，请核对'
            : cloneKey(row.clone_url) !== cloneKey(row.remoteUrl)
              ? '远端克隆地址已变化，请核对项目配置'
              : row.archived
                ? '远端仓库已归档'
                : undefined,
    ]),
  );
}
