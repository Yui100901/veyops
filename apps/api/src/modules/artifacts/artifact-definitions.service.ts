import {
  BadRequestException,
  Body,
  ConflictException,
  Controller,
  Get,
  Injectable,
  NotFoundException,
  Param,
  ParseUUIDPipe,
  Patch,
  Post,
  Put,
  Req,
} from '@nestjs/common';
import {
  ArrayMaxSize,
  ArrayUnique,
  IsArray,
  IsIn,
  IsString,
  IsUUID,
  Length,
  MaxLength,
  ValidateIf,
} from 'class-validator';
import type { Kysely, Transaction } from 'kysely';
import { randomUUID } from 'node:crypto';
import { DatabaseService } from '../../core/database/database.service';
import type { Database, ProjectArtifactDefinitionsTable } from '../../core/database/schema';
import { AuditService } from '../audit/audit.service';
import { Roles } from '../auth/auth.decorators';
import type { AuthRequest } from '../auth/auth.guard';
import { simplifiedImageName } from '../execution-graphs/simplified-flow-definition';
import { lockProjectGraph, requireProject } from '../projects/project-guards';
import { artifactEnvironmentVariable } from './artifact-environment-variable';
import { artifactRelativePath } from './artifact-relative-path';

type ArtifactDefinitionKind = ProjectArtifactDefinitionsTable['kind'];

class UpdateArtifactDefinitionDto {
  @ValidateIf((_dto, value) => value !== undefined)
  @IsString()
  @Length(1, 255)
  name?: string;

  @ValidateIf((_dto, value) => value !== undefined)
  @IsString()
  @MaxLength(1000)
  description?: string;

  @ValidateIf((_dto, value) => value !== undefined)
  @IsArray()
  @ArrayMaxSize(100)
  @ArrayUnique()
  @IsUUID(undefined, { each: true })
  serviceIds?: string[];

  @ValidateIf((_dto, value) => value !== undefined)
  @IsString()
  @Length(1, 1024)
  relativePath?: string;
}

class ReplaceServiceArtifactDefinitionsDto {
  @IsArray()
  @ArrayMaxSize(100)
  @ArrayUnique()
  @IsUUID(undefined, { each: true })
  artifactDefinitionIds!: string[];
}

export class CreateArtifactDefinitionDto extends UpdateArtifactDefinitionDto {
  @IsString()
  @Length(1, 255)
  slug!: string;

  @IsIn(['FILE', 'DIRECTORY', 'DOCKER_IMAGE'])
  kind!: ArtifactDefinitionKind;
}

function definitionName(value = '') {
  const name = value.trim();
  if (!name || /\p{Cc}/u.test(value)) throw new BadRequestException('请输入有效的产物名称');
  return name;
}

function definitionSlug(kind: ArtifactDefinitionKind, value: string) {
  if (kind === 'DOCKER_IMAGE') {
    const name = simplifiedImageName(value);
    if (!name) throw new BadRequestException('镜像产物标识须使用有效的 Docker 镜像仓库名称');
    return name;
  }
  const slug = value.trim();
  if (!/^[a-z0-9][a-z0-9._-]{0,254}$/.test(slug))
    throw new BadRequestException(
      '产物标识须以小写字母或数字开头，可使用小写字母、数字、点、下划线和短横线',
    );
  return slug;
}

export async function requireArtifactDefinition(
  db: Kysely<Database>,
  projectId: string,
  id: string,
) {
  const definition = await db
    .selectFrom('project_artifact_definitions')
    .selectAll()
    .where('project_id', '=', projectId)
    .where('id', '=', id)
    .executeTakeFirst();
  if (!definition) throw new NotFoundException('项目产物定义不存在');
  return definition;
}

export async function assertArtifactDefinitionService(
  db: Kysely<Database>,
  projectId: string,
  id: string,
  serviceId: string,
) {
  const definition = await requireArtifactDefinition(db, projectId, id);
  const service = await db
    .selectFrom('services')
    .select('id')
    .where('id', '=', serviceId)
    .where('project_id', '=', projectId)
    .where('archived_at', 'is', null)
    .executeTakeFirst();
  if (!service) throw new NotFoundException('项目服务已归档或不存在');
  const associations = await db
    .selectFrom('project_artifact_definition_services')
    .select('service_id')
    .where('artifact_definition_id', '=', definition.id)
    .execute();
  if (associations.length && !associations.some(({ service_id }) => service_id === serviceId))
    throw new ConflictException('该产物未关联此项目服务');
  return definition;
}

export async function setArtifactDefinitionsForService(
  tx: Transaction<Database>,
  projectId: string,
  serviceId: string,
  artifactDefinitionIds: string[],
) {
  if (artifactDefinitionIds.length) {
    const definitions = await tx
      .selectFrom('project_artifact_definitions')
      .select('id')
      .where('project_id', '=', projectId)
      .where('id', 'in', artifactDefinitionIds)
      .execute();
    if (definitions.length !== artifactDefinitionIds.length)
      throw new BadRequestException('请选择当前项目的产物定义');
  }
  await tx
    .deleteFrom('project_artifact_definition_services')
    .where('service_id', '=', serviceId)
    .execute();
  if (artifactDefinitionIds.length)
    await tx
      .insertInto('project_artifact_definition_services')
      .values(
        artifactDefinitionIds.map((artifact_definition_id) => ({
          artifact_definition_id,
          service_id: serviceId,
        })),
      )
      .execute();
}

@Injectable()
export class ArtifactDefinitionsService {
  constructor(
    private readonly database: DatabaseService,
    private readonly audit: AuditService,
  ) {}

  private async read(db: Kysely<Database>, projectId: string, id?: string) {
    const rows = await db
      .selectFrom('project_artifact_definitions as definition')
      .innerJoin('projects as project', 'project.id', 'definition.project_id')
      .leftJoin(
        'project_artifact_definition_services as association',
        'association.artifact_definition_id',
        'definition.id',
      )
      .selectAll('definition')
      .select('project.slug as projectSlug')
      .select('association.service_id')
      .where('definition.project_id', '=', projectId)
      .$if(id !== undefined, (query) => query.where('definition.id', '=', id!))
      .orderBy('definition.name')
      .orderBy('definition.slug')
      .orderBy('association.service_id')
      .execute();

    const definitions = new Map<
      string,
      {
        id: string;
        projectId: string;
        name: string;
        slug: string;
        environmentVariable: string;
        qualifiedIdentifier: string;
        kind: ArtifactDefinitionKind;
        relativePath: string | null;
        description: string;
        serviceIds: string[];
        createdAt: number;
        updatedAt: number;
      }
    >();
    for (const row of rows) {
      const definition = definitions.get(row.id) ?? {
        id: row.id,
        projectId: row.project_id,
        name: row.name,
        slug: row.slug,
        environmentVariable: artifactEnvironmentVariable(row.slug),
        qualifiedIdentifier: row.projectSlug + '/' + row.slug,
        kind: row.kind,
        relativePath: row.relative_path,
        description: row.description,
        serviceIds: [],
        createdAt: row.created_at,
        updatedAt: row.updated_at,
      };
      if (row.service_id) definition.serviceIds.push(row.service_id);
      definitions.set(row.id, definition);
    }
    return [...definitions.values()];
  }

  private async requireView(db: Kysely<Database>, projectId: string, id: string) {
    const [definition] = await this.read(db, projectId, id);
    if (!definition) throw new NotFoundException('项目产物定义不存在');
    return definition;
  }

  async list(projectId: string) {
    await requireProject(this.database.db, projectId);
    return this.read(this.database.db, projectId);
  }

  async get(projectId: string, id: string) {
    await requireProject(this.database.db, projectId);
    return this.requireView(this.database.db, projectId, id);
  }

  async create(
    projectId: string,
    input: CreateArtifactDefinitionDto,
    userId: string,
    transaction?: Transaction<Database>,
  ) {
    const name = definitionName(input.name);
    const slug = definitionSlug(input.kind, input.slug);
    const id = randomUUID();
    const relativePath = artifactRelativePath(input.kind, input.relativePath);
    const write = async (tx: Transaction<Database>) => {
      const now = Date.now();
      const inserted = await tx
        .insertInto('project_artifact_definitions')
        .values({
          id,
          project_id: projectId,
          name,
          slug,
          kind: input.kind,
          relative_path: relativePath,
          description: input.description?.trim() ?? '',
          created_at: now,
          updated_at: now,
        })
        .onConflict((conflict) => conflict.columns(['project_id', 'slug']).doNothing())
        .returning('id')
        .executeTakeFirst();
      if (!inserted) throw new ConflictException('当前项目已有此产物标识');
      const serviceIds = input.serviceIds ?? [];
      await this.setServices(tx, projectId, id, serviceIds);
      await this.audit.record(
        userId,
        'artifact_definition.create',
        'artifact_definition',
        id,
        { projectId, name, slug, kind: input.kind, relativePath, serviceIds },
        tx,
      );
      return this.requireView(tx, projectId, id);
    };
    if (transaction) return write(transaction);
    return this.database.db.transaction().execute(async (tx) => {
      await lockProjectGraph(tx);
      await requireProject(tx, projectId);
      return write(tx);
    });
  }

  async update(projectId: string, id: string, input: UpdateArtifactDefinitionDto, userId: string) {
    return this.database.db.transaction().execute(async (tx) => {
      await lockProjectGraph(tx);
      await requireProject(tx, projectId);
      const definition = await requireArtifactDefinition(tx, projectId, id);
      const name = input.name === undefined ? definition.name : definitionName(input.name);
      const relativePath =
        input.relativePath === undefined
          ? definition.relative_path
          : artifactRelativePath(definition.kind, input.relativePath);
      if (input.serviceIds !== undefined)
        await this.setServices(tx, projectId, id, input.serviceIds);
      await tx
        .updateTable('project_artifact_definitions')
        .set({
          name,
          description: input.description?.trim() ?? definition.description,
          relative_path: relativePath,
          updated_at: Date.now(),
        })
        .where('id', '=', id)
        .execute();
      await this.audit.record(
        userId,
        'artifact_definition.update',
        'artifact_definition',
        id,
        {
          projectId,
          ...(input.name !== undefined && { name }),
          ...(input.relativePath !== undefined && { relativePath }),
          ...(input.serviceIds !== undefined && { serviceIds: input.serviceIds }),
        },
        tx,
      );
      return this.requireView(tx, projectId, id);
    });
  }

  async replaceForService(
    projectId: string,
    serviceId: string,
    artifactDefinitionIds: string[],
    userId: string,
  ) {
    return this.database.db.transaction().execute(async (tx) => {
      await lockProjectGraph(tx);
      await requireProject(tx, projectId);
      const service = await tx
        .selectFrom('services')
        .select('id')
        .where('id', '=', serviceId)
        .where('project_id', '=', projectId)
        .where('archived_at', 'is', null)
        .executeTakeFirst();
      if (!service) throw new NotFoundException('项目服务已归档或不存在');
      await setArtifactDefinitionsForService(tx, projectId, serviceId, artifactDefinitionIds);
      await tx
        .updateTable('services')
        .set((eb) => ({ revision: eb('revision', '+', 1), updated_at: Date.now() }))
        .where('id', '=', serviceId)
        .execute();
      await this.audit.record(
        userId,
        'service.artifact_definitions.replace',
        'service',
        serviceId,
        { projectId, artifactDefinitionIds },
        tx,
      );
      return { artifactDefinitionIds };
    });
  }

  private async setServices(
    tx: Transaction<Database>,
    projectId: string,
    id: string,
    serviceIds: string[],
  ) {
    if (serviceIds.length) {
      const services = await tx
        .selectFrom('services')
        .select('id')
        .where('project_id', '=', projectId)
        .where('id', 'in', serviceIds)
        .where((eb) =>
          eb.or([
            eb('archived_at', 'is', null),
            eb.exists(
              eb
                .selectFrom('project_artifact_definition_services')
                .select('artifact_definition_id')
                .where('artifact_definition_id', '=', id)
                .whereRef('service_id', '=', 'services.id'),
            ),
          ]),
        )
        .execute();
      if (services.length !== serviceIds.length)
        throw new BadRequestException('请选择当前项目中未归档的服务');
    }
    await tx
      .deleteFrom('project_artifact_definition_services')
      .where('artifact_definition_id', '=', id)
      .execute();
    if (serviceIds.length)
      await tx
        .insertInto('project_artifact_definition_services')
        .values(serviceIds.map((service_id) => ({ artifact_definition_id: id, service_id })))
        .execute();
  }
}

@Controller('projects/:projectId')
export class ArtifactDefinitionsController {
  constructor(private readonly definitions: ArtifactDefinitionsService) {}

  @Get('artifact-definitions')
  list(@Param('projectId', ParseUUIDPipe) projectId: string) {
    return this.definitions.list(projectId);
  }

  @Get('artifact-definitions/:definitionId')
  get(
    @Param('projectId', ParseUUIDPipe) projectId: string,
    @Param('definitionId', ParseUUIDPipe) definitionId: string,
  ) {
    return this.definitions.get(projectId, definitionId);
  }

  @Post('artifact-definitions')
  @Roles('ADMIN', 'OPERATOR')
  create(
    @Param('projectId', ParseUUIDPipe) projectId: string,
    @Body() body: CreateArtifactDefinitionDto,
    @Req() req: AuthRequest,
  ) {
    return this.definitions.create(projectId, body, req.user.id);
  }

  @Patch('artifact-definitions/:definitionId')
  @Roles('ADMIN', 'OPERATOR')
  update(
    @Param('projectId', ParseUUIDPipe) projectId: string,
    @Param('definitionId', ParseUUIDPipe) definitionId: string,
    @Body() body: UpdateArtifactDefinitionDto,
    @Req() req: AuthRequest,
  ) {
    return this.definitions.update(projectId, definitionId, body, req.user.id);
  }

  @Put('services/:serviceId/artifact-definitions')
  @Roles('ADMIN', 'OPERATOR')
  replaceForService(
    @Param('projectId', ParseUUIDPipe) projectId: string,
    @Param('serviceId', ParseUUIDPipe) serviceId: string,
    @Body() body: ReplaceServiceArtifactDefinitionsDto,
    @Req() req: AuthRequest,
  ) {
    return this.definitions.replaceForService(
      projectId,
      serviceId,
      body.artifactDefinitionIds,
      req.user.id,
    );
  }
}
