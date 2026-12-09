import { readableSource, visibleRepos } from '../git-sources/catalog-access';
import {
  activeRepos,
  catalogPage,
  ImportSelection,
  matches,
  resolveSelection,
  sourceNotices,
} from '../git-sources/project-catalog';
import { cloneKey } from '../git-sources/provider';
import {
  BadRequestException,
  Body,
  ConflictException,
  Controller,
  Delete,
  ForbiddenException,
  Get,
  Global,
  HttpCode,
  HttpException,
  Injectable,
  Module,
  NotFoundException,
  Param,
  ParseUUIDPipe,
  Patch,
  Post,
  Query,
  Req,
} from '@nestjs/common';
import { OmitType } from '@nestjs/swagger';
import { randomUUID } from 'node:crypto';
import { Type } from 'class-transformer';
import { sql, type Selectable, type Transaction } from 'kysely';
import type { Database } from '../../core/database/schema';
import {
  Allow,
  ArrayMaxSize,
  ArrayUnique,
  IsArray,
  IsBoolean,
  IsIn,
  IsInt,
  IsObject,
  IsOptional,
  IsString,
  IsUUID,
  Matches,
  MaxLength,
  Min,
  MinLength,
  ValidateIf,
  ValidateNested,
} from 'class-validator';
import { DatabaseService } from '../../core/database/database.service';
import { compileCanvas } from '../execution-graphs/execution-graph-canvas';
import { expandGraphTemplate } from '../execution-graphs/graph-flow-templates';
import { AuditService } from '../audit/audit.service';
import {
  ArtifactDefinitionsService,
  CreateArtifactDefinitionDto,
  setArtifactDefinitionsForService,
} from '../artifacts/artifact-definitions.service';
import { Roles } from '../auth/auth.decorators';
import type { CurrentUser } from '../auth/auth.decorators';
import type { AuthRequest } from '../auth/auth.guard';
import { recentDeployments } from '../deployments/deployment-history';
import {
  CreateEnvironmentSetDto,
  EnvironmentSetsModule,
  EnvironmentSetsService,
} from './environment-sets.service';
import { byProject, projectAddressDto, projectAddressLinks } from './project-card-data';
import {
  MonitorLocationInput,
  syncServiceLogSources,
  type ServiceLogConfig,
} from '../service-logs/service-log-config';
import {
  GenerateServiceAddressesDto,
  generateServiceAddresses,
  projectServices,
  saveServiceAddresses,
  serviceDto,
} from './service-addresses';
import { pipelineSourceRepositories } from '../pipelines/pipeline-node-config';
import type { PipelineDefinition } from '../pipelines/pipeline.types';
import {
  graphDeliveryEnvironment,
  graphDeliveryEnvironmentSlug,
  graphUnscopedArtifactServiceSlug,
} from '../pipelines/delivery-execution-profile';
import { assertProjectResourceRemovable } from './project-resource-protection';
import { projectResourceInventory } from './project-resource-references';
import { relativePath } from '../pipelines/pipeline.validation';
import {
  DeploymentSelectionDto,
  directDeploymentSelection,
  selectedServerIds,
  storedDeploymentSelection,
  type DeploymentSelection,
} from '../deployment-targets/deployment-selection';
import { SystemSettingsService } from '../system/system-settings.service';
import {
  lockProjectGraph,
  operationProjectId,
  operationProjectSlug,
  requireProject,
} from './project-guards';
import {
  branchCache,
  httpCloneUrl,
  isGitCredentialType,
  RepositoryMetadataController,
  RepositoryMetadataService,
} from './repository-metadata.service';

const projectResourceIdentifier = /^[a-z0-9][a-z0-9-]{0,62}$/;

class ProjectDto {
  @IsString() @MinLength(1) @MaxLength(100) name!: string;
  @IsString() @Matches(projectResourceIdentifier) slug!: string;
  @IsOptional() @IsString() @MaxLength(2000) description?: string;
  @IsOptional() @IsArray() @ArrayMaxSize(20) @IsString({ each: true }) tags?: string[];
}
class RepositoryDto {
  @IsString() @MinLength(1) @MaxLength(100) name!: string;
  @IsString() @MaxLength(2048) cloneUrl!: string;
  // Accepted for older clients. The remote HEAD determines the recorded default branch.
  @IsOptional() @IsString() @MaxLength(100) defaultBranch?: string;
  @IsOptional() @IsUUID() credentialId?: string | null;
  @IsOptional() @IsIn(['GITHUB', 'GITLAB', 'GITEA', 'BITBUCKET', 'CUSTOM']) provider?: string;
  @IsOptional() @IsString() @MaxLength(2000) description?: string;
}
class ServiceLogsDto implements ServiceLogConfig {
  @ValidateIf((o) => o.locations === undefined || o.enabled !== undefined)
  @IsBoolean()
  enabled!: boolean;
  @ValidateIf((o) => o.locations === undefined || o.mode !== undefined)
  @IsIn(['DOCKER', 'SYSTEMD'])
  mode!: ServiceLogConfig['mode'];
  @ValidateIf((o) => o.locations === undefined || o.serverIds !== undefined)
  @IsArray()
  @ArrayMaxSize(100)
  @ArrayUnique()
  @IsUUID(undefined, { each: true })
  serverIds!: string[];
  @ValidateIf((_o, value) => value !== undefined)
  @IsArray()
  @ArrayMaxSize(100)
  @ValidateNested({ each: true })
  @Type(() => MonitorLocationInput)
  locations?: MonitorLocationInput[];
}

class ServiceDto {
  @ValidateIf((_dto, value) => value !== undefined)
  @IsObject()
  @ValidateNested()
  @Type(() => ServiceLogsDto)
  logCollection?: ServiceLogsDto;
  @ValidateIf((_object, value) => value !== undefined)
  @IsString()
  @MinLength(1)
  @MaxLength(100)
  name?: string;
  @ValidateIf((_object, value) => value !== undefined)
  @IsString()
  @Matches(projectResourceIdentifier)
  slug?: string;
  @ValidateIf((_object, value) => value !== undefined)
  @IsIn(['WEB', 'API', 'WORKER', 'SCHEDULED_JOB', 'STATIC_SITE', 'DOCKER_SERVICE', 'CUSTOM'])
  serviceType?: string;
  @IsOptional() @IsString() @MaxLength(2000) description?: string;
  @Allow() addresses?: unknown;
  @ValidateIf((_object, value) => value !== undefined)
  @IsArray()
  @ArrayMaxSize(100)
  @ArrayUnique()
  @IsUUID(undefined, { each: true })
  artifactDefinitionIds?: string[];
}
class UpdateServiceDto extends ServiceDto {
  @IsInt() @Min(1) expectedRevision!: number;
}

class InitialServiceAddressDto {
  @IsString() @MinLength(1) @MaxLength(100) name!: string;
  @IsString() @MaxLength(2048) url!: string;
}

class InitialServiceDto extends OmitType(ServiceDto, ['addresses', 'artifactDefinitionIds']) {
  @ValidateIf((_dto, value) => value !== undefined)
  @IsArray()
  @ArrayMaxSize(100)
  @IsObject({ each: true })
  @ValidateNested({ each: true })
  @Type(() => InitialServiceAddressDto)
  addresses?: InitialServiceAddressDto[];
}

class InitialArtifactDefinitionDto extends OmitType(CreateArtifactDefinitionDto, ['serviceIds']) {
  @ValidateIf((_dto, value) => value !== undefined)
  @IsArray()
  @ArrayMaxSize(20)
  @ArrayUnique()
  @Matches(projectResourceIdentifier, { each: true })
  serviceSlugs?: string[];
}

class CreateProjectDto extends ProjectDto {
  @ValidateIf((_dto, value) => value !== undefined)
  @IsArray()
  @ArrayMaxSize(20)
  @IsObject({ each: true })
  @ValidateNested({ each: true })
  @Type(() => RepositoryDto)
  repositories?: RepositoryDto[];

  @ValidateIf((_dto, value) => value !== undefined)
  @IsArray()
  @ArrayMaxSize(20)
  @IsObject({ each: true })
  @ValidateNested({ each: true })
  @Type(() => InitialServiceDto)
  services?: InitialServiceDto[];

  @ValidateIf((_dto, value) => value !== undefined)
  @IsArray()
  @ArrayMaxSize(20)
  @IsObject({ each: true })
  @ValidateNested({ each: true })
  @Type(() => InitialArtifactDefinitionDto)
  artifactDefinitions?: InitialArtifactDefinitionDto[];

  @ValidateIf((_dto, value) => value !== undefined)
  @IsArray()
  @ArrayMaxSize(20)
  @IsObject({ each: true })
  @ValidateNested({ each: true })
  @Type(() => CreateEnvironmentSetDto)
  environmentSets?: CreateEnvironmentSetDto[];
}
export class EnvironmentDto {
  @ValidateIf((_object, value) => value !== undefined)
  @IsString()
  @MinLength(1)
  @MaxLength(100)
  name?: string;
  @ValidateIf((_object, value) => value !== undefined)
  @IsString()
  @Matches(projectResourceIdentifier)
  slug?: string;
  @ValidateIf((_object, value) => value !== undefined)
  @IsIn(['DEVELOPMENT', 'TESTING', 'STAGING', 'PRODUCTION', 'CUSTOM'])
  environmentType?: 'DEVELOPMENT' | 'TESTING' | 'STAGING' | 'PRODUCTION' | 'CUSTOM';
  @IsOptional() @IsString() @MaxLength(2000) description?: string;
  @IsOptional() @IsString() @MaxLength(300) repositoryEnvFile?: string | null;
  @IsOptional()
  @IsObject()
  @ValidateNested()
  @Type(() => DeploymentSelectionDto)
  defaultTargetSelection?: DeploymentSelectionDto | null;
}

const repositoryDto = (row: Selectable<Database['repositories']>, cache = branchCache(row)) => ({
  id: row.id,
  name: row.name,
  cloneUrl: row.clone_url,
  provider: row.provider,
  defaultBranch: cache.defaultBranch,
  branchSyncStatus: cache.status,
  branchCount: cache.branches.length,
  branchNames: cache.syncedAt === null ? null : cache.branches.map(({ name }) => name),
  tagCount: cache.tags?.length ?? null,
  tagNames: cache.tags,
  credentialId: row.credential_id,
  description: row.description,
});
const environmentDto = (row: Selectable<Database['environments']>) => ({
  id: row.id,
  name: row.name,
  slug: row.slug,
  environmentType: row.environment_type,
  repositoryEnvFile: row.repository_env_file,
  defaultTargetSelection: storedDeploymentSelection(row.default_target_selection_json) ?? null,
  description: row.description,
});

function hasConstraint(error: unknown, ...codes: string[]) {
  return codes.includes((error as { code?: string } | null)?.code ?? '');
}

const initialResourceLabels = {
  repositories: '仓库',
  services: '服务',
  artifactDefinitions: '产物',
  environmentSets: '变量集合',
};

async function writeInitialResources<T, R>(
  items: T[] | undefined,
  section: keyof typeof initialResourceLabels,
  write: (item: T) => Promise<R>,
) {
  const results: R[] = [];
  for (const [index, item] of (items ?? []).entries()) {
    try {
      results.push(await write(item));
    } catch (error) {
      if (!(error instanceof HttpException)) throw error;
      const response = error.getResponse() as
        | string
        | {
            details?: {
              fieldErrors?: { path: (string | number)[]; code: string; message: string }[];
            };
          };
      const fieldErrors = typeof response === 'string' ? undefined : response.details?.fieldErrors;
      const message = `第 ${index + 1} 项${initialResourceLabels[section]} · ${error.message}`;
      throw new HttpException(
        {
          message,
          details: {
            fieldErrors: fieldErrors?.map((field) => ({
              ...field,
              path: [section, index, ...field.path],
            })),
          },
        },
        error.getStatus(),
      );
    }
  }
  return results;
}

@Injectable()
export class ProjectsService {
  constructor(
    private readonly database: DatabaseService,
    private readonly audit: AuditService,
    private readonly metadata: RepositoryMetadataService,
    private readonly settings: SystemSettingsService,
    private readonly artifactDefinitions: ArtifactDefinitionsService,
    private readonly environmentSets: EnvironmentSetsService,
  ) {}
  async list(includeAddresses = false) {
    const db = this.database.db;
    const activeProjects = db
      .selectFrom('projects')
      .where('deleted_at', 'is', null)
      .where('id', '!=', operationProjectId);
    const [rows, services, envs, environmentSets, addresses] = await Promise.all([
      activeProjects.selectAll().orderBy('created_at', 'desc').execute(),
      db
        .selectFrom('services')
        .select(['project_id as projectId', 'id', 'name'])
        .where('project_id', 'in', activeProjects.select('id'))
        .where('archived_at', 'is', null)
        .where('slug', '!=', graphUnscopedArtifactServiceSlug)
        .orderBy('name')
        .orderBy('id')
        .execute(),
      db
        .selectFrom('environments')
        .select(['project_id'])
        .where('archived_at', 'is', null)
        .where('slug', '!=', graphDeliveryEnvironmentSlug)
        .execute(),
      db
        .selectFrom('project_environment_sets')
        .select('project_id as projectId')
        .where('archived_at', 'is', null)
        .execute(),
      includeAddresses
        ? projectAddressLinks(db)
            .where('service.project_id', 'in', activeProjects.select('id'))
            .execute()
        : [],
    ]);
    const links = byProject(addresses.map(projectAddressDto));
    const serviceLists = byProject(services);
    const sets = byProject(environmentSets);
    return rows.map((r) => ({
      id: r.id,
      name: r.name,
      slug: r.slug,
      description: r.description,
      tags: JSON.parse(r.tags_json) as string[],
      status: r.status,
      createdAt: r.created_at,
      serviceCount: serviceLists.get(r.id)?.length ?? 0,
      environmentCount: envs.filter((e) => e.project_id === r.id).length,
      environmentSetCount: sets.get(r.id)?.length ?? 0,
      ...(includeAddresses && {
        services: serviceLists.get(r.id) ?? [],
        addresses: links.get(r.id) ?? [],
      }),
    }));
  }
  async get(id: string, includeArchived = false, allowOperationContext = false) {
    if (id === operationProjectId && !allowOperationContext)
      throw new NotFoundException('项目不存在');
    const db = this.database.db;
    let query = db.selectFrom('projects').selectAll().where('id', '=', id);
    if (!includeArchived) query = query.where('deleted_at', 'is', null);
    const project = await query.executeTakeFirst();
    if (!project) throw new NotFoundException('项目不存在');
    const [repositories, services, environments, environmentSets, notices] = await Promise.all([
      db
        .selectFrom('repositories')
        .selectAll()
        .where('project_id', '=', id)
        .where('archived_at', 'is', null)
        .orderBy('created_at')
        .execute(),
      projectServices(db, id),
      db
        .selectFrom('environments')
        .selectAll()
        .where('project_id', '=', id)
        .where('archived_at', 'is', null)
        .where('slug', '!=', graphDeliveryEnvironmentSlug)
        .orderBy('created_at')
        .execute(),
      db
        .selectFrom('project_environment_sets')
        .select((eb) => eb.fn.countAll<number>().as('count'))
        .where('project_id', '=', id)
        .where('archived_at', 'is', null)
        .executeTakeFirstOrThrow(),
      sourceNotices(db, id),
    ]);
    return {
      id: project.id,
      ...(includeArchived && { archived: project.deleted_at !== null }),
      name: project.name,
      slug: project.slug,
      description: project.description,
      tags: JSON.parse(project.tags_json) as string[],
      status: project.status,
      createdAt: project.created_at,
      serviceCount: services.length,
      environmentCount: environments.length,
      environmentSetCount: Number(environmentSets.count),
      repositories: repositories.map((row) => ({
        ...repositoryDto(row),
        sourceNotice: notices.get(row.id),
      })),
      services,
      environments: environments.map(environmentDto),
    };
  }
  async deliveryContext(id: string) {
    const project = await this.get(id, true, true);
    const db = this.database.db;
    const [archivedServices, archivedEnvironments, archivedRepositories] = await Promise.all([
      db
        .selectFrom('services')
        .select(['id', 'name'])
        .where('project_id', '=', id)
        .where('archived_at', 'is not', null)
        .where('slug', '!=', graphUnscopedArtifactServiceSlug)
        .orderBy('name')
        .execute(),
      db
        .selectFrom('environments')
        .select(['id', 'name'])
        .where('project_id', '=', id)
        .where('archived_at', 'is not', null)
        .where('slug', '!=', graphDeliveryEnvironmentSlug)
        .orderBy('name')
        .execute(),
      db
        .selectFrom('repositories')
        .select('id')
        .where('project_id', '=', id)
        .where('archived_at', 'is not', null)
        .execute(),
    ]);
    return {
      ...project,
      archivedServices,
      archivedEnvironments,
      archivedRepositories: archivedRepositories.map(({ id }) => id),
    };
  }
  async detail(id: string) {
    const project = await this.get(id);
    const db = this.database.db;
    const [deploymentRows, deployments] = await Promise.all([
      db
        .selectFrom('deployment_targets as targets')
        .leftJoin('deployment_target_servers as members', 'members.target_id', 'targets.id')
        .select([
          'targets.id as id',
          'targets.name as name',
          'targets.description as description',
          'members.server_id as serverId',
        ])
        .where(
          'targets.id',
          'in',
          db
            .selectFrom('service_environment_configs as configs')
            .innerJoin('services', 'services.id', 'configs.service_id')
            .innerJoin('environments', 'environments.id', 'configs.environment_id')
            .select('configs.target_id')
            .where('services.project_id', '=', id)
            .where('services.archived_at', 'is', null)
            .where('environments.archived_at', 'is', null),
        )
        .orderBy('targets.name')
        .orderBy('targets.id')
        .orderBy('members.sort_order')
        .execute(),
      recentDeployments(db, { projectId: id }),
    ]);
    const deploymentTargets = new Map<
      string,
      { id: string; name: string; description: string; serverIds: string[] }
    >();
    for (const { serverId, ...target } of deploymentRows) {
      const entry = deploymentTargets.get(target.id) ?? { ...target, serverIds: [] };
      if (serverId) entry.serverIds.push(serverId);
      deploymentTargets.set(target.id, entry);
    }
    return {
      ...project,
      deploymentTargets: [...deploymentTargets.values()],
      recentDeployments: deployments,
    };
  }

  async serviceRecentDeployments(projectId: string, serviceId: string, environmentId?: string) {
    const db = this.database.db;
    await requireProject(db, projectId);
    const service = await db
      .selectFrom('services')
      .select('id')
      .where('id', '=', serviceId)
      .where('project_id', '=', projectId)
      .where('archived_at', 'is', null)
      .executeTakeFirst();
    if (!service) throw new NotFoundException('服务不在当前项目中');
    if (environmentId) {
      const environment = await db
        .selectFrom('environments')
        .select('id')
        .where('id', '=', environmentId)
        .where('project_id', '=', projectId)
        .where('archived_at', 'is', null)
        .where('slug', '!=', graphDeliveryEnvironmentSlug)
        .executeTakeFirst();
      if (!environment) throw new NotFoundException('环境不在当前项目中');
    }
    return recentDeployments(db, { projectId, serviceId, environmentId }, 5);
  }

  async serviceRecentGraphRuns(projectId: string, serviceId: string) {
    await this.serviceDetail(projectId, serviceId);
    return this.graphRunsByService(projectId, 5, serviceId);
  }

  async recentServiceGraphRuns(projectId: string) {
    await requireProject(this.database.db, projectId);
    const rows = await this.graphRunsByService(projectId, 1);
    return Object.fromEntries(rows.map((row) => [row.serviceId, row]));
  }

  private graphRunsByService(projectId: string, limit: number, serviceId?: string) {
    const db = this.database.db;
    const actual = db
      .selectFrom('execution_node_runs as node')
      .innerJoin('tasks as task', 'task.id', 'node.task_id')
      .select(['node.run_id as runId', 'task.service_id as serviceId'])
      .where('task.project_id', '=', projectId)
      .where('task.service_id', 'is not', null);
    const planService =
      this.database.client === 'postgres'
        ? sql<string>`cast(${sql.ref('node.dispatch_json')} as jsonb) ->> 'serviceId'`
        : sql<string>`json_extract(${sql.ref('node.dispatch_json')}, '$.serviceId')`;
    const pending = db
      .selectFrom('execution_node_runs as node')
      .innerJoin('execution_flow_runs as graphRun', 'graphRun.id', 'node.run_id')
      .select(['node.run_id as runId', planService.as('serviceId')])
      .where('graphRun.project_id', '=', projectId)
      .where('graphRun.status', 'in', ['QUEUED', 'WAITING', 'RUNNING'])
      .where('node.status', 'in', ['PENDING', 'WAITING', 'QUEUED', 'RUNNING'])
      .where('node.node_type', 'in', ['BUILD', 'DEPLOY_ARTIFACT', 'ROLLBACK_ARTIFACT'])
      .where('node.dispatch_json', 'is not', null);
    const serviceTasks = db
      .selectFrom(actual.union(pending).as('linked'))
      .innerJoin('services as service', 'service.id', 'linked.serviceId')
      .select(['linked.runId', 'service.id as serviceId'])
      .where('service.project_id', '=', projectId)
      .where('service.archived_at', 'is', null)
      .where('service.slug', '!=', graphUnscopedArtifactServiceSlug)
      .$if(!!serviceId, (query) => query.where('service.id', '=', serviceId!));
    const ranked = db
      .selectFrom('execution_flow_runs as run')
      .innerJoin(serviceTasks.as('serviceRun'), 'serviceRun.runId', 'run.id')
      .select([
        'run.id',
        'run.project_id as projectId',
        'run.flow_id as flowId',
        'run.flow_name as flowName',
        'run.version',
        'run.status',
        'run.created_at as createdAt',
        'run.finished_at as finishedAt',
        'serviceRun.serviceId',
      ])
      .where('run.project_id', '=', projectId)
      .where('run.deleted_at', 'is', null)
      .select(({ fn }) =>
        fn
          .agg<number>('row_number', [])
          .over((window) =>
            window
              .partitionBy('serviceRun.serviceId')
              .orderBy('run.created_at', 'desc')
              .orderBy('run.id', 'desc'),
          )
          .as('rank'),
      );
    return db
      .selectFrom(ranked.as('ranked'))
      .select([
        'id',
        'projectId',
        'flowId',
        'flowName',
        'version',
        'status',
        'createdAt',
        'finishedAt',
        'serviceId',
      ])
      .where('rank', '<=', limit)
      .orderBy('rank')
      .execute();
  }

  async resourceReferences(projectId: string) {
    await requireProject(this.database.db, projectId);
    return projectResourceInventory(this.database.db, projectId);
  }
  async create(dto: CreateProjectDto, user: CurrentUser) {
    if (dto.slug === operationProjectSlug) throw new BadRequestException('项目标识由系统保留');
    const id = randomUUID();
    const now = Date.now();
    let repositoryIds: string[];
    try {
      repositoryIds = await this.database.db.transaction().execute(async (tx) => {
        await lockProjectGraph(tx);
        await tx
          .insertInto('projects')
          .values({
            id,
            name: dto.name,
            slug: dto.slug,
            description: dto.description || '',
            tags_json: JSON.stringify(dto.tags || []),
            status: 'ACTIVE',
            created_by: user.id,
            created_at: now,
            updated_at: now,
          })
          .execute();
        await tx
          .insertInto('execution_graphs')
          .values({
            id,
            project_id: id,
            revision: 1,
            draft_json: JSON.stringify(
              compileCanvas(
                expandGraphTemplate('MINIMAL_CI_CD', undefined, 'FLOW_V2').canvas,
                false,
              ),
            ),
            created_at: now,
            updated_at: now,
          })
          .execute();
        await this.audit.record(user.id, 'project.create', 'project', id, {}, tx);
        const repositories = await writeInitialResources(dto.repositories, 'repositories', (repo) =>
          this.writeRepository(id, repo, user, undefined, tx),
        );
        const services = await writeInitialResources(dto.services, 'services', (service) =>
          this.service(id, service, user.id, undefined, tx),
        );
        const serviceIds = new Map(services.map((item) => [item.slug, item.id]));
        await writeInitialResources(dto.artifactDefinitions, 'artifactDefinitions', (artifact) => {
          const { serviceSlugs, ...input } = artifact;
          const associated = serviceSlugs?.map((slug) => {
            const serviceId = serviceIds.get(slug);
            if (!serviceId) throw new BadRequestException('请选择本次创建的服务');
            return serviceId;
          });
          return this.artifactDefinitions.create(
            id,
            { ...input, serviceIds: associated },
            user.id,
            tx,
          );
        });
        await writeInitialResources(dto.environmentSets, 'environmentSets', (set) =>
          this.environmentSets.save(id, set, user, undefined, tx),
        );
        return repositories.map(({ id: repositoryId }) => repositoryId);
      });
    } catch (error) {
      if (hasConstraint(error, 'SQLITE_CONSTRAINT_UNIQUE', '23505'))
        throw new ConflictException('项目标识已存在');
      throw error;
    }
    // Remote discovery can fail after the project and resource definitions are durable.
    await Promise.allSettled(
      repositoryIds.map((repoId) => this.metadata.refreshBranches(id, repoId, 5_000)),
    );
    return this.get(id);
  }
  async update(id: string, dto: ProjectDto, userId: string) {
    await requireProject(this.database.db, id);
    if (dto.slug === operationProjectSlug) throw new BadRequestException('项目标识由系统保留');
    try {
      await this.database.db
        .updateTable('projects')
        .set({
          name: dto.name,
          slug: dto.slug,
          description: dto.description || '',
          tags_json: JSON.stringify(dto.tags || []),
          updated_at: Date.now(),
        })
        .where('id', '=', id)
        .where('deleted_at', 'is', null)
        .execute();
    } catch {
      throw new ConflictException('项目标识已存在');
    }
    await this.audit.record(userId, 'project.update', 'project', id);
    return this.get(id);
  }
  async remove(id: string, userId: string) {
    await this.database.db.transaction().execute(async (tx) => {
      await lockProjectGraph(tx);
      await requireProject(tx, id);
      await tx
        .updateTable('projects')
        .set({ deleted_at: Date.now(), updated_at: Date.now() })
        .where('id', '=', id)
        .execute();
    });
    await this.audit.record(userId, 'project.delete', 'project', id);
    return { success: true };
  }
  async repository(
    projectId: string,
    dto: RepositoryDto,
    user: CurrentUser,
    repositoryId?: string,
  ) {
    const row = await this.database.db.transaction().execute(async (tx) => {
      await lockProjectGraph(tx);
      if (!repositoryId && /^https?:\/\//i.test(dto.cloneUrl)) {
        if (dto.credentialId && user.role !== 'ADMIN')
          throw new ForbiddenException('仅管理员可绑定仓库凭据');
        await requireProject(tx, projectId);
        const key = cloneKey(dto.cloneUrl);
        const sameUrl = (
          await activeRepos(tx, projectId)
            .select(['id', 'credential_id', 'clone_url', 'git_remote_id'])
            .execute()
        ).filter((r) => cloneKey(r.clone_url) === key);
        const bound = sameUrl.filter((r) => r.git_remote_id);
        // Explicit manual bindings may intentionally use different checkout identities.
        const rows = bound.length
          ? bound
          : sameUrl.filter((r) => r.credential_id === (dto.credentialId ?? null));
        if (rows.length > 1)
          throw new ConflictException('存在多个匹配的项目仓库，请在项目仓库列表中选择');
        if (rows[0]) {
          if (dto.credentialId && dto.credentialId !== rows[0].credential_id)
            throw new ConflictException('项目已有该仓库，请在仓库编辑中修改检出凭据');
          return activeRepos(tx, projectId)
            .selectAll()
            .where('id', '=', rows[0].id)
            .executeTakeFirstOrThrow();
        }
      }
      return this.writeRepository(projectId, dto, user, repositoryId, tx);
    });
    const cache = branchCache(row);
    return repositoryDto(
      row,
      cache.status === 'CURRENT'
        ? cache
        : await this.metadata.refreshBranches(projectId, row.id, 5_000),
    );
  }

  sourcePage(
    project: string,
    source: string,
    role: CurrentUser['role'],
    q: string,
    offset: number,
    ids?: string,
  ) {
    return catalogPage(this.database.db, project, source, role, q, offset, ids);
  }
  async importSources(project: string, sourceId: string, dto: ImportSelection, user: CurrentUser) {
    if (dto.credentialId && user.role !== 'ADMIN')
      throw new ForbiddenException('仅管理员可绑定检出凭据');
    if (new Set(dto.selections.map((x) => x.remoteId)).size !== dto.selections.length)
      throw new BadRequestException('仓库选择重复');
    const result = await this.database.db.transaction().execute(async (tx) => {
      await lockProjectGraph(tx);
      await requireProject(tx, project);
      const source = await readableSource(tx, sourceId);
      const summaries = await visibleRepos(tx, sourceId, user.role)
        .where(
          'r.remote_id',
          'in',
          dto.selections.map((x) => x.remoteId),
        )
        .execute();
      if (summaries.length !== dto.selections.length)
        throw new ConflictException('部分仓库已不可见，请刷新并重新选择');
      const existing = await activeRepos(tx, project).selectAll().execute(),
        result = [];
      for (const selected of dto.selections) {
        const remote = summaries.find((r) => r.remote_id === selected.remoteId)!;
        const found = resolveSelection(
          matches(existing, source.instance, remote),
          selected.existingRepositoryId,
        );
        const row =
          found ??
          (await this.writeRepository(
            project,
            {
              name: remote.name.slice(0, 100),
              cloneUrl: remote.clone_url,
              description: remote.description,
              provider: source.provider,
              credentialId: dto.credentialId,
            },
            user,
            undefined,
            tx,
          ));
        if (!found || row.git_source_id !== sourceId) {
          await tx
            .updateTable('repositories')
            .set({
              git_source_id: sourceId,
              git_instance: source.instance,
              git_remote_id: remote.remote_id,
            })
            .where('id', '=', row.id)
            .execute();
          Object.assign(row, {
            git_source_id: sourceId,
            git_instance: source.instance,
            git_remote_id: remote.remote_id,
          });
          if (!found) existing.push(row);
        }
        result.push({ row, created: !found });
      }
      await this.audit.record(
        user.id,
        'project.git-source.import',
        'project',
        project,
        { sourceId, repositoryIds: result.map((x) => x.row.id) },
        tx,
      );
      return result;
    });
    const repositories = [];
    for (let i = 0; i < result.length; i += 4)
      repositories.push(
        ...(await Promise.all(
          result
            .slice(i, i + 4)
            .map(async ({ row, created }) =>
              repositoryDto(
                row,
                created
                  ? await this.metadata.refreshBranches(project, row.id, 5000)
                  : branchCache(row),
              ),
            ),
        )),
      );
    return repositories;
  }
  private async writeRepository(
    projectId: string,
    dto: RepositoryDto,
    user: CurrentUser,
    repositoryId?: string,
    transaction?: Transaction<Database>,
  ) {
    const db = transaction ?? this.database.db;
    await requireProject(db, projectId);
    const current = repositoryId
      ? await db
          .selectFrom('repositories')
          .selectAll()
          .where('project_id', '=', projectId)
          .where('id', '=', repositoryId)
          .where('archived_at', 'is', null)
          .executeTakeFirst()
      : undefined;
    if (repositoryId && !current) throw new NotFoundException('仓库不存在');
    const isHttp = /^https?:\/\//i.test(dto.cloneUrl);
    const cloneUrl = isHttp ? httpCloneUrl(dto.cloneUrl) : dto.cloneUrl;
    if (!isHttp && !/^git@[a-zA-Z0-9_.-]+:[\w./-]+(?:\.git)?$/.test(cloneUrl))
      throw new BadRequestException('请使用 HTTPS URL 或 git@host:path 格式');
    const credentialId =
      dto.credentialId === undefined ? (current?.credential_id ?? null) : dto.credentialId;
    if (
      user.role !== 'ADMIN' &&
      (credentialId !== (current?.credential_id ?? null) ||
        (credentialId && cloneUrl !== current?.clone_url))
    )
      throw new ForbiddenException('仅管理员可修改仓库凭据或使用该凭据的地址');
    if (
      credentialId &&
      (credentialId !== current?.credential_id || cloneUrl !== current?.clone_url)
    ) {
      const credential = await db
        .selectFrom('credentials')
        .select('type')
        .where('id', '=', credentialId)
        .where('status', '=', 'ACTIVE')
        .executeTakeFirst();
      if (
        !credential ||
        !(isHttp ? isGitCredentialType(credential.type) : credential.type === 'SSH_KEY')
      )
        throw new BadRequestException('凭据无效或与仓库协议不匹配');
    }
    const now = current ? Math.max(Date.now(), current.updated_at + 1) : Date.now();
    const id = repositoryId ?? randomUUID();
    const accessChanged =
      !current || cloneUrl !== current.clone_url || credentialId !== current.credential_id;
    const bound =
      current?.git_source_id && cloneUrl !== current.clone_url
        ? await db
            .selectFrom('git_source_repos')
            .select('clone_url')
            .where('source_id', '=', current.git_source_id)
            .where('remote_id', '=', current.git_remote_id!)
            .executeTakeFirst()
        : undefined;
    const values = {
      name: dto.name,
      ...(current?.git_source_id &&
        cloneKey(cloneUrl) !== cloneKey(current.clone_url) &&
        (!bound || cloneKey(bound.clone_url) !== cloneKey(cloneUrl)) && {
          git_source_id: null,
          git_instance: null,
          git_remote_id: null,
        }),
      clone_url: cloneUrl,
      credential_id: credentialId,
      ...(accessChanged && {
        default_branch: '',
        branch_cache_json: null,
        branch_request_id: null,
        branch_error: null,
        branch_checked_at: null,
      }),
      provider: dto.provider ?? current?.provider ?? 'CUSTOM',
      description: dto.description ?? current?.description ?? '',
      updated_at: now,
    };
    const row = current
      ? await db
          .updateTable('repositories')
          .set(values)
          .where('id', '=', id)
          .where('project_id', '=', projectId)
          .where('archived_at', 'is', null)
          .where('updated_at', '=', current.updated_at)
          .returningAll()
          .executeTakeFirst()
      : await db
          .insertInto('repositories')
          .values({ id, project_id: projectId, created_at: now, ...values })
          .returningAll()
          .executeTakeFirstOrThrow();
    if (!row) throw new ConflictException('仓库已变化，请刷新后重试');
    await this.audit.record(
      user.id,
      current ? 'repository.update' : 'repository.create',
      'project',
      projectId,
      { repositoryId: id },
      transaction,
    );
    return row;
  }
  async listServices(projectId: string) {
    const db = this.database.db;
    await requireProject(db, projectId);
    return projectServices(db, projectId);
  }
  async serviceDetail(projectId: string, serviceId: string) {
    const db = this.database.db;
    await requireProject(db, projectId);
    const [service] = await projectServices(db, projectId, serviceId);
    if (!service) throw new NotFoundException('服务不存在');
    return service;
  }

  async generateServiceAddresses(projectId: string, input: GenerateServiceAddressesDto) {
    const db = this.database.db;
    await requireProject(db, projectId);
    return generateServiceAddresses(db, input);
  }

  async service(
    projectId: string,
    dto: ServiceDto | UpdateServiceDto,
    userId: string,
    serviceId?: string,
    transaction?: Transaction<Database>,
  ) {
    const id = serviceId ?? randomUUID();
    const name = dto.name?.trim();
    if (dto.name !== undefined && !name) throw new BadRequestException('请输入服务名称');
    const expectedRevision = 'expectedRevision' in dto ? dto.expectedRevision : undefined;
    const write = async (tx: Transaction<Database>) => {
      const now = Date.now();
      const values = {
        name,
        slug: dto.slug,
        service_type: dto.serviceType,
        description: dto.description ?? undefined,
        updated_at: now,
      };
      const previous = serviceId
        ? await tx
            .selectFrom('services')
            .select(['revision', 'name'])
            .where('id', '=', serviceId)
            .where('project_id', '=', projectId)
            .where('archived_at', 'is', null)
            .executeTakeFirst()
        : undefined;
      if (serviceId && !previous) throw new NotFoundException('服务不存在');
      if (previous && previous.revision !== expectedRevision) {
        throw new ConflictException({
          message: '服务已被其他用户修改，请重新载入当前版本',
          details: { currentRevision: previous.revision },
        });
      }
      let row: Selectable<Database['services']>;
      if (previous) {
        row = await tx
          .updateTable('services')
          .set({ ...values, revision: previous.revision + 1 })
          .where('id', '=', id)
          .where('revision', '=', previous.revision)
          .returningAll()
          .executeTakeFirstOrThrow();
      } else {
        if (!name || !dto.slug) throw new BadRequestException('新服务必须设置名称和标识');
        const project = await tx
          .selectFrom('projects')
          .select('slug')
          .where('id', '=', projectId)
          .executeTakeFirstOrThrow();
        const baseName = project.slug + '.' + dto.slug;
        const reserved = await tx
          .selectFrom('services')
          .select('id')
          .where('runtime_name', '=', baseName)
          .executeTakeFirst();
        row = await tx
          .insertInto('services')
          .values({
            ...values,
            id,
            name,
            slug: dto.slug,
            project_id: projectId,
            runtime_name: reserved ? baseName + '.' + id : baseName,
            service_type: dto.serviceType ?? 'WEB',
            created_at: now,
          })
          .returningAll()
          .executeTakeFirstOrThrow();
      }
      const { addresses, removedIds } = await saveServiceAddresses(tx, id, dto.addresses);
      if (dto.logCollection) {
        const config = await syncServiceLogSources(tx, projectId, id, dto.logCollection);
        row = await tx
          .updateTable('services')
          .set({ log_settings_json: JSON.stringify(config) })
          .where('id', '=', id)
          .returningAll()
          .executeTakeFirstOrThrow();
      }
      if (name && previous && name !== previous.name) {
        await tx
          .updateTable('service_monitors')
          .set((eb) => ({ name, revision: eb('revision', '+', 1) }))
          .where('service_id', '=', id)
          .where('name', '=', previous.name)
          .execute();
      }
      if (dto.artifactDefinitionIds !== undefined)
        await setArtifactDefinitionsForService(tx, projectId, id, dto.artifactDefinitionIds);
      await this.audit.record(
        userId,
        serviceId ? 'service.update' : 'service.create',
        'project',
        projectId,
        {
          serviceId: id,
          revision: row.revision,
          removedAddressIds: removedIds,
          ...(dto.logCollection && { logCollection: dto.logCollection }),
          ...(dto.artifactDefinitionIds !== undefined && {
            artifactDefinitionIds: dto.artifactDefinitionIds,
          }),
        },
        tx,
      );
      return serviceDto(row, addresses);
    };
    try {
      if (transaction) return await write(transaction);
      return await this.database.db.transaction().execute(async (tx) => {
        await lockProjectGraph(tx);
        await requireProject(tx, projectId);
        return write(tx);
      });
    } catch (error: unknown) {
      if (hasConstraint(error, 'SQLITE_CONSTRAINT_UNIQUE', '23505'))
        throw new ConflictException('该项目中服务标识已存在');
      throw error;
    }
  }
  async environment(
    projectId: string,
    dto: EnvironmentDto,
    userId: string,
    environmentId?: string,
  ) {
    if (environmentId === graphDeliveryEnvironment(projectId).id)
      throw new NotFoundException('环境不存在');
    const db = this.database.db;
    await requireProject(db, projectId);
    const now = Date.now();
    const id = environmentId ?? randomUUID();
    if (!environmentId && (!dto.name || !dto.slug))
      throw new BadRequestException('新环境必须设置名称和标识');
    let selection: DeploymentSelection | undefined;
    if (dto.defaultTargetSelection) {
      const defaults = await this.settings.get(projectId);
      selection = directDeploymentSelection(
        dto.defaultTargetSelection,
        defaults.defaultMaxParallelTargets,
      );
      if (!selection) throw new BadRequestException('请选择环境默认发布的服务器或服务器分组');
    }
    const values = {
      name: dto.name,
      slug: dto.slug,
      environment_type: dto.environmentType,
      repository_env_file:
        dto.repositoryEnvFile === undefined
          ? undefined
          : dto.repositoryEnvFile
            ? relativePath(dto.repositoryEnvFile)
            : null,
      default_target_selection_json:
        dto.defaultTargetSelection === undefined
          ? undefined
          : selection
            ? JSON.stringify(selection)
            : null,
      description: dto.description ?? undefined,
      updated_at: now,
    };
    const row = await db
      .transaction()
      .execute(async (tx) => {
        await lockProjectGraph(tx);
        await requireProject(tx, projectId);
        if (selection) await selectedServerIds(tx, selection);
        return (
          environmentId
            ? tx
                .updateTable('environments')
                .set(values)
                .where('id', '=', id)
                .where('project_id', '=', projectId)
                .where('archived_at', 'is', null)
            : tx.insertInto('environments').values({
                id,
                project_id: projectId,
                created_at: now,
                ...values,
                name: dto.name!,
                slug: dto.slug!,
              })
        )
          .returningAll()
          .executeTakeFirst();
      })
      .catch((error: unknown) => {
        if (hasConstraint(error, 'SQLITE_CONSTRAINT_UNIQUE', '23505'))
          throw new ConflictException('该项目中环境标识已存在');
        throw error;
      });
    if (!row) throw new NotFoundException('环境不存在');
    await this.audit.record(
      userId,
      environmentId ? 'environment.update' : 'environment.create',
      'project',
      projectId,
      { environmentId: id },
    );
    return environmentDto(row);
  }

  async removeResource(
    projectId: string,
    table: 'repositories' | 'services' | 'environments',
    id: string,
    userId: string,
  ) {
    if (table === 'environments' && id === graphDeliveryEnvironment(projectId).id)
      throw new NotFoundException('环境不存在');
    const resourceType = {
      repositories: 'REPOSITORY',
      services: 'SERVICE',
      environments: 'ENVIRONMENT',
    } as const;
    await this.database.db.transaction().execute(async (tx) => {
      await lockProjectGraph(tx);
      await requireProject(tx, projectId);
      const current = await tx
        .selectFrom(table)
        .select('id')
        .where('id', '=', id)
        .where('project_id', '=', projectId)
        .where('archived_at', 'is', null)
        .executeTakeFirst();
      if (!current) throw new NotFoundException('项目资源不存在');
      await assertProjectResourceRemovable(
        tx,
        { resourceType: resourceType[table], resourceId: id },
        projectId,
      );

      if (table === 'repositories' || table === 'services') {
        // UUID v8 profiles are generated by the graph engine for historical tasks. Explicit
        // Pipeline definitions still exposed to old callers use ordinary UUIDs.
        let definitions = tx
          .selectFrom('pipeline_versions as version')
          .innerJoin('pipelines', 'pipelines.id', 'version.pipeline_id')
          .select('version.definition_json')
          .where('pipelines.project_id', '=', projectId)
          .where('pipelines.enabled', '=', 1)
          .where('pipelines.id', 'not like', '________-____-8___-%');
        if (table === 'services') definitions = definitions.where('pipelines.service_id', '=', id);
        const rows = await definitions.execute();
        if (
          table === 'services'
            ? rows.length > 0
            : rows.some(({ definition_json }) =>
                pipelineSourceRepositories(
                  JSON.parse(definition_json) as PipelineDefinition,
                ).includes(id),
              )
        )
          throw new ConflictException('资源被可运行的旧交付配置引用');
      }
      const now = Date.now();
      await tx
        .updateTable(table)
        .set({ archived_at: now, updated_at: now })
        .where('id', '=', id)
        .execute();
      await this.audit.record(
        userId,
        resourceType[table].toLowerCase() + '.archive',
        'project',
        projectId,
        { resourceId: id },
        tx,
      );
    });
    return { success: true, archived: true };
  }
}
@Controller('projects')
class ProjectsController {
  constructor(private readonly service: ProjectsService) {}
  @Get() list(@Query('include') include?: string) {
    return this.service.list(include === 'addresses');
  }
  @Get(':id/resource-references') resourceReferences(@Param('id') id: string) {
    return this.service.resourceReferences(id);
  }
  @Get(':id') get(@Param('id') id: string) {
    return this.service.detail(id);
  }
  @Get(':id/delivery-context') deliveryContext(@Param('id') id: string) {
    return this.service.deliveryContext(id);
  }
  @Get(':id/services') listServices(@Param('id', ParseUUIDPipe) id: string) {
    return this.service.listServices(id);
  }
  @Post(':id/services/generate-addresses')
  @HttpCode(200)
  @Roles('ADMIN', 'OPERATOR')
  generateAddresses(
    @Param('id', ParseUUIDPipe) id: string,
    @Body() input: GenerateServiceAddressesDto,
  ) {
    return this.service.generateServiceAddresses(id, input);
  }
  @Get(':id/services/:serviceId') serviceDetail(
    @Param('id', ParseUUIDPipe) id: string,
    @Param('serviceId', ParseUUIDPipe) serviceId: string,
  ) {
    return this.service.serviceDetail(id, serviceId);
  }
  @Get(':id/services/:serviceId/recent-deployments') serviceRecentDeployments(
    @Param('id', ParseUUIDPipe) id: string,
    @Param('serviceId', ParseUUIDPipe) serviceId: string,
    @Query('environmentId', new ParseUUIDPipe({ optional: true })) environmentId?: string,
  ) {
    return this.service.serviceRecentDeployments(id, serviceId, environmentId);
  }
  @Get(':id/services/:serviceId/recent-graph-runs') serviceRecentGraphRuns(
    @Param('id', ParseUUIDPipe) id: string,
    @Param('serviceId', ParseUUIDPipe) serviceId: string,
  ) {
    return this.service.serviceRecentGraphRuns(id, serviceId);
  }
  @Get(':id/recent-service-graph-runs') recentServiceGraphRuns(
    @Param('id', ParseUUIDPipe) id: string,
  ) {
    return this.service.recentServiceGraphRuns(id);
  }
  @Roles('ADMIN', 'OPERATOR') @Post() create(
    @Body() dto: CreateProjectDto,
    @Req() req: AuthRequest,
  ) {
    return this.service.create(dto, req.user);
  }
  @Roles('ADMIN', 'OPERATOR') @Patch(':id') update(
    @Param('id') id: string,
    @Body() dto: ProjectDto,
    @Req() req: AuthRequest,
  ) {
    return this.service.update(id, dto, req.user.id);
  }
  @Roles('ADMIN', 'OPERATOR') @Delete(':id') remove(
    @Param('id') id: string,
    @Req() req: AuthRequest,
  ) {
    return this.service.remove(id, req.user.id);
  }
  @Roles('ADMIN', 'OPERATOR') @Get(':id/git-sources/:source/repositories') catalog(
    @Param('id', ParseUUIDPipe) id: string,
    @Param('source', ParseUUIDPipe) source: string,
    @Req() req: AuthRequest,
    @Query('q') q = '',
    @Query('offset') offset = '0',
    @Query('ids') ids?: string,
  ) {
    return this.service.sourcePage(id, source, req.user.role, q, Number(offset), ids);
  }
  @Roles('ADMIN', 'OPERATOR') @Post(':id/git-sources/:source/repositories') importCatalog(
    @Param('id', ParseUUIDPipe) id: string,
    @Param('source', ParseUUIDPipe) source: string,
    @Body() dto: ImportSelection,
    @Req() req: AuthRequest,
  ) {
    return this.service.importSources(id, source, dto, req.user);
  }
  @Roles('ADMIN', 'OPERATOR') @Post(':id/repositories') repository(
    @Param('id') id: string,
    @Body() dto: RepositoryDto,
    @Req() req: AuthRequest,
  ) {
    return this.service.repository(id, dto, req.user);
  }
  @Roles('ADMIN', 'OPERATOR') @Post(':id/services') serviceCreate(
    @Param('id') id: string,
    @Body() dto: ServiceDto,
    @Req() req: AuthRequest,
  ) {
    return this.service.service(id, dto, req.user.id);
  }
  @Roles('ADMIN', 'OPERATOR') @Patch(':id/repositories/:resourceId') updateRepository(
    @Param('id') id: string,
    @Param('resourceId') resourceId: string,
    @Body() dto: RepositoryDto,
    @Req() req: AuthRequest,
  ) {
    return this.service.repository(id, dto, req.user, resourceId);
  }
  @Roles('ADMIN', 'OPERATOR') @Patch(':id/services/:resourceId') updateService(
    @Param('id') id: string,
    @Param('resourceId') resourceId: string,
    @Body() dto: UpdateServiceDto,
    @Req() req: AuthRequest,
  ) {
    return this.service.service(id, dto, req.user.id, resourceId);
  }
  @Roles('ADMIN', 'OPERATOR') @Delete(':id/repositories/:resourceId') removeRepository(
    @Param('id') id: string,
    @Param('resourceId') resourceId: string,
    @Req() req: AuthRequest,
  ) {
    return this.service.removeResource(id, 'repositories', resourceId, req.user.id);
  }
  @Roles('ADMIN', 'OPERATOR') @Delete(':id/services/:resourceId') removeService(
    @Param('id') id: string,
    @Param('resourceId') resourceId: string,
    @Req() req: AuthRequest,
  ) {
    return this.service.removeResource(id, 'services', resourceId, req.user.id);
  }
}
@Global()
@Module({
  imports: [EnvironmentSetsModule],
  controllers: [ProjectsController, RepositoryMetadataController],
  providers: [ProjectsService, RepositoryMetadataService],
  exports: [ProjectsService, RepositoryMetadataService],
})
export class ProjectsModule {}
