import {
  BadRequestException,
  Body,
  ConflictException,
  Controller,
  Delete,
  Get,
  HttpCode,
  Injectable,
  NotFoundException,
  Param,
  Patch,
  Post,
  Req,
} from '@nestjs/common';
import { IsOptional, IsString, IsUUID, Length, ValidateIf } from 'class-validator';
import { randomUUID } from 'node:crypto';
import type { Selectable, Transaction } from 'kysely';
import { DatabaseService } from '../../core/database/database.service';
import type { Database, RegistriesTable } from '../../core/database/schema';
import { AuditService } from '../audit/audit.service';
import { Roles } from '../auth/auth.decorators';
import type { AuthRequest } from '../auth/auth.guard';
import { CredentialsService } from '../credentials/credentials.service';
import {
  checkRegistryConnection,
  registryAddress,
  registryImagePage,
  registryTagDigests,
} from './registry-connection';
import { lockProjectGraph } from '../projects/project-guards';
import { cacheRegistryPage } from './registry-browse-cache';
import { assertProjectResourceRemovable } from '../projects/project-resource-protection';

class RegistryDto {
  @IsString() @Length(1, 120) name!: string;
  @IsString() @Length(1, 259) registryUrl!: string;
  @IsOptional() @IsUUID() credentialId?: string | null;
}

class UpdateRegistryDto {
  @ValidateIf((_, value) => value !== undefined) @IsString() @Length(1, 120) name?: string;
  @ValidateIf((_, value) => value !== undefined) @IsString() @Length(1, 259) registryUrl?: string;
  @IsOptional() @IsUUID() credentialId?: string | null;
}

function present(registry: Selectable<RegistriesTable>) {
  return {
    id: registry.id,
    name: registry.name,
    registryUrl: registry.registry_url,
    credentialId: registry.credential_id,
    createdAt: registry.created_at,
  };
}

type RegistryArtifact = {
  artifactId: string;
  projectId: string;
  projectName: string;
  definitionId: string | null;
  name: string;
  reference: string;
  digest: string;
};

export async function lockRegistry(tx: Transaction<Database>, id: string) {
  // Pipeline versions store Registry references in JSON, so their writers take the same row lock.
  const registry = await tx
    .updateTable('registries')
    .set((eb) => ({ name: eb.ref('name') }))
    .where('id', '=', id)
    .returning('id')
    .executeTakeFirst();
  if (!registry) throw new NotFoundException('Registry不存在');
}

@Injectable()
export class RegistriesService {
  constructor(
    private readonly database: DatabaseService,
    private readonly audit: AuditService,
    private readonly credentials: CredentialsService,
  ) {}
  async list() {
    return (
      await this.database.db
        .selectFrom('registries')
        .selectAll()
        .orderBy('created_at', 'desc')
        .execute()
    ).map(present);
  }
  private async row(id: string) {
    const row = await this.database.db
      .selectFrom('registries')
      .selectAll()
      .where('id', '=', id)
      .executeTakeFirst();
    if (!row) throw new NotFoundException('Registry不存在');
    return row;
  }
  async get(id: string) {
    return present(await this.row(id));
  }
  private async assertCredential(id: string) {
    const credential = await this.database.db
      .selectFrom('credentials')
      .select(['type', 'status'])
      .where('id', '=', id)
      .executeTakeFirst();
    if (
      !credential ||
      credential.status !== 'ACTIVE' ||
      !['DOCKER_REGISTRY', 'USERNAME_PASSWORD'].includes(credential.type)
    )
      throw new BadRequestException('请选择启用的 Registry 用户名密码凭据');
  }
  private name(value: string) {
    const name = value.trim();
    if (!name) throw new BadRequestException('请输入镜像仓库名称');
    return name;
  }
  async create(dto: RegistryDto, userId: string) {
    const registryUrl = registryAddress(dto.registryUrl);
    if (dto.credentialId) await this.assertCredential(dto.credentialId);
    const id = randomUUID();
    await this.database.db
      .insertInto('registries')
      .values({
        id,
        name: this.name(dto.name),
        registry_url: registryUrl,
        credential_id: dto.credentialId ?? null,
        created_at: Date.now(),
      })
      .execute();
    await this.audit.record(userId, 'registry.create', 'registry', id);
    return this.get(id);
  }
  async update(id: string, dto: UpdateRegistryDto, userId: string) {
    const address = dto.registryUrl === undefined ? undefined : registryAddress(dto.registryUrl);
    if (dto.credentialId) await this.assertCredential(dto.credentialId);
    return this.database.db.transaction().execute(async (tx) => {
      await lockRegistry(tx, id);
      const current = await tx
        .selectFrom('registries')
        .selectAll()
        .where('id', '=', id)
        .executeTakeFirstOrThrow();
      const registry = present(current);
      if (
        address &&
        address !== registry.registryUrl &&
        registry.credentialId &&
        dto.credentialId === undefined
      )
        throw new BadRequestException('变更地址时请重新选择凭据，或改为匿名访问');
      const name = dto.name === undefined ? undefined : this.name(dto.name);
      if (name === undefined && address === undefined && dto.credentialId === undefined)
        return registry;
      const changedAccess =
        (address !== undefined && address !== registry.registryUrl) ||
        (dto.credentialId !== undefined && dto.credentialId !== registry.credentialId);
      const updated = await tx
        .updateTable('registries')
        .set({
          name,
          registry_url: address,
          credential_id: dto.credentialId,
          ...(changedAccess && { cache_revision: current.cache_revision + 1 }),
        })
        .where('id', '=', id)
        .returningAll()
        .executeTakeFirst();
      if (!updated) throw new NotFoundException('Registry不存在');
      if (changedAccess)
        await tx.deleteFrom('registry_repositories').where('registry_id', '=', id).execute();
      await this.audit.record(userId, 'registry.update', 'registry', id, {}, tx);
      return present(updated);
    });
  }
  async remove(id: string, userId: string) {
    const referenced = () =>
      new ConflictException('镜像仓库被 Pipeline 版本或镜像产物引用，不能删除');
    try {
      await this.database.db.transaction().execute(async (tx) => {
        await lockProjectGraph(tx);
        await lockRegistry(tx, id);
        await assertProjectResourceRemovable(tx, { resourceType: 'REGISTRY', resourceId: id });
        const artifact = await tx
          .selectFrom('artifacts')
          .select('id')
          .where('registry_id', '=', id)
          .executeTakeFirst();
        if (artifact) throw referenced();
        const versions = await tx
          .selectFrom('pipeline_versions')
          .select('definition_json')
          .execute();
        if (versions.some(({ definition_json }) => JSON.parse(definition_json)?.registryId === id))
          throw referenced();
        await tx.deleteFrom('registries').where('id', '=', id).execute();
      });
    } catch (error) {
      if (
        error &&
        typeof error === 'object' &&
        'code' in error &&
        ['SQLITE_CONSTRAINT_FOREIGNKEY', 'SQLITE_CONSTRAINT_TRIGGER', '23503'].includes(
          String(error.code),
        )
      )
        throw referenced();
      throw error;
    }
    await this.audit.record(userId, 'registry.delete', 'registry', id);
    return { success: true };
  }
  private async registryLogin(registry: Awaited<ReturnType<RegistriesService['get']>>) {
    let login: { username: string; password: string } | undefined;
    if (registry.credentialId) {
      await this.assertCredential(registry.credentialId);
      try {
        const { username, password } = await this.credentials.decrypt(registry.credentialId);
        if (
          !username ||
          username.includes(':') ||
          !password ||
          username.length + password.length > 4096
        )
          throw new Error();
        login = { username, password };
      } catch {
        throw new BadRequestException(
          '无法读取 Registry 凭据，请检查凭据是否包含有效的用户名和密码',
        );
      }
    }
    return login;
  }
  async connection(id: string) {
    const registry = await this.get(id);
    return { address: registry.registryUrl, login: await this.registryLogin(registry) };
  }
  async imagePage(id: string, repository?: string, after?: string) {
    const row = await this.row(id);
    const registry = present(row);
    const login = await this.registryLogin(registry);
    const page = await registryImagePage(registry.registryUrl, login, repository, after);
    const artifactsByRepo = await this.artifactsForRepositories(
      registry,
      repository === undefined ? page.entries : [repository],
    );
    const artifacts = repository === undefined ? [] : artifactsByRepo[repository];
    const tagDigests =
      repository && artifacts.length
        ? await registryTagDigests(registry.registryUrl, repository, page.entries, login)
        : {};
    await this.database.db.transaction().execute(async (tx) => {
      const valid = await tx
        .updateTable('registries')
        .set((eb) => ({ cache_revision: eb.ref('cache_revision') }))
        .where('id', '=', id)
        .where('cache_revision', '=', row.cache_revision)
        .returning('id')
        .executeTakeFirst();
      if (!valid) throw new ConflictException('镜像仓库连接已更改，请重新加载');
      await cacheRegistryPage(tx, id, repository, after, page);
    });
    if (repository === undefined)
      return {
        registryId: id,
        repositories: page.entries,
        next: page.next,
        repositoryArtifacts: artifactsByRepo,
      };
    return {
      registryId: id,
      repository,
      tags: page.entries,
      next: page.next,
      artifacts,
      tagDigests,
    };
  }
  private async artifactsForRepositories(
    registry: ReturnType<typeof present>,
    repositories: string[],
  ): Promise<Record<string, RegistryArtifact[]>> {
    const byRepository = new Map(
      repositories.map((repository) => [repository, new Map<string, RegistryArtifact>()]),
    );
    if (!byRepository.size) return {};
    const prefix = registry.registryUrl + '/';
    const fullNames = Array.from(byRepository.keys(), (name) => prefix + name);
    const rows = await this.database.db
      .selectFrom('artifacts as a')
      .innerJoin('projects as p', 'p.id', 'a.project_id')
      .leftJoin('project_artifact_definitions as d', 'd.id', 'a.artifact_definition_id')
      .where('p.deleted_at', 'is', null)
      .where('a.artifact_type', '=', 'DOCKER_IMAGE')
      .where('a.lifecycle_state', '=', 'ACTIVE')
      .where('a.pruned_at', 'is', null)
      .where('a.temporary_root_id', 'is', null)
      .where((eb) =>
        eb.or([
          eb('a.registry_id', '=', registry.id),
          eb.and([eb('a.registry_id', 'is', null), eb('a.image_repository', 'in', fullNames)]),
        ]),
      )
      .select([
        'a.id',
        'a.logical_artifact_id',
        'a.project_id',
        'p.name as projectName',
        'a.artifact_definition_id',
        'd.name',
        'a.artifact_name',
        'a.storage_type',
        'a.storage_key',
        'a.physical_json',
      ])
      .orderBy('a.created_at', 'desc')
      .execute();
    for (const row of rows) {
      const published = row.physical_json && JSON.parse(row.physical_json)?.publishedImage;
      const reference: unknown =
        row.storage_type === 'REGISTRY_IMAGE' ? row.storage_key : published?.reference;
      if (typeof reference !== 'string' || !reference.startsWith(prefix)) continue;
      const separator = reference.lastIndexOf('@');
      if (separator < prefix.length) continue;
      const artifacts = byRepository.get(reference.slice(prefix.length, separator));
      const digest = reference.slice(separator + 1);
      if (!artifacts || !/^sha256:[a-f0-9]{64}$/.test(digest)) continue;
      const artifactId = row.logical_artifact_id ?? row.id;
      if (artifacts.has(artifactId)) continue;
      artifacts.set(artifactId, {
        artifactId,
        projectId: row.project_id,
        projectName: row.projectName,
        definitionId: row.artifact_definition_id,
        name: row.name ?? row.artifact_name ?? artifactId,
        reference,
        digest,
      });
    }
    return Object.fromEntries(
      Array.from(byRepository, ([name, versions]) => [name, [...versions.values()]]),
    );
  }
  async test(id: string, userId: string) {
    const registry = await this.get(id);
    const result = await checkRegistryConnection(
      registryAddress(registry.registryUrl),
      await this.registryLogin(registry),
    );
    await this.audit.record(userId, 'registry.test', 'registry', id, {
      success: result.success,
      authenticated: result.authenticated,
    });
    return result;
  }
}
@Controller('registries')
export class RegistriesController {
  constructor(private readonly service: RegistriesService) {}
  @Get() list() {
    return this.service.list();
  }
  @Post() @Roles('ADMIN') create(@Body() dto: RegistryDto, @Req() req: AuthRequest) {
    return this.service.create(dto, req.user.id);
  }
  @Patch(':id') @Roles('ADMIN') update(
    @Param('id') id: string,
    @Body() dto: UpdateRegistryDto,
    @Req() req: AuthRequest,
  ) {
    return this.service.update(id, dto, req.user.id);
  }
  @Delete(':id') @Roles('ADMIN') remove(@Param('id') id: string, @Req() req: AuthRequest) {
    return this.service.remove(id, req.user.id);
  }
  @Post(':id/test') @HttpCode(200) @Roles('ADMIN') test(
    @Param('id') id: string,
    @Req() req: AuthRequest,
  ) {
    return this.service.test(id, req.user.id);
  }
}
