import {
  BadRequestException,
  ConflictException,
  HttpException,
  Injectable,
  NotFoundException,
} from '@nestjs/common';
import { randomUUID } from 'node:crypto';
import type { Kysely, Selectable, Transaction } from 'kysely';
import { DatabaseService } from '../../core/database/database.service';
import type { Database } from '../../core/database/schema';
import {
  assertArtifactDefinitionService,
  requireArtifactDefinition,
} from '../artifacts/artifact-definitions.service';
import { AuditService } from '../audit/audit.service';
import { lockProjectGraph, operationProjectId, requireProject } from '../projects/project-guards';
import { graphResourceReferences } from '../projects/project-resource-references';
import { unavailableReference } from '../projects/project-resource-protection';
import { canvasIssues, compileCanvas, withDraftCanvas } from './execution-graph-canvas';
import {
  type GraphDefinition,
  type GraphFlow,
  type GraphNode,
  type SaveGraphDraftDto,
} from './execution-graph-definition';
import { GraphCompileError, type GraphArtifactType, type GraphDiagnostic } from './graph-fields';
import { expandGraphTemplate, type ExpandGraphTemplateDto } from './graph-flow-templates';
import { GraphTriggersService } from './graph-triggers.service';
import {
  fixedFlowServerIds,
  simplifiedEffectiveFinish,
  simplifiedReleaseImages,
  simplifiedUsesExistingArtifact,
  type HistoricalSimplifiedExecution,
  type HistoricalSimplifiedRelease,
  validateSimplifiedSourceDirectories,
} from './simplified-flow-definition';

const unsupportedDraft = '执行图仅支持简化执行链，请使用 FLOW_V2 画布';

function readStoredDraft(json: string) {
  const definition = JSON.parse(json) as GraphDefinition;
  let review: GraphDiagnostic | undefined;
  if (definition.canvas?.model === 'FLOW_V2') {
    const nodes = [
      ...definition.canvas.nodes,
      ...(definition.canvas.templates ?? []),
      ...definition.flows.flatMap(({ nodes }) => nodes),
    ];
    for (const { id, name, start, finish, build } of nodes) {
      const remove = (value: object, keys: string[], fieldId: string) => {
        for (const key of keys) {
          if (!Object.hasOwn(value, key)) continue;
          Reflect.deleteProperty(value, key);
          review ??= {
            flowId: id,
            nodeId: id,
            fieldId,
            fieldSection: 'execution',
            message: `「${name}」的旧入口配置需要复核。请选择本流程唯一的执行服务器并保存草稿`,
          };
        }
      };
      if (finish) {
        Reflect.deleteProperty(finish, 'excludePaths');
        Reflect.deleteProperty(finish, 'retention');
      }
      if (build) remove(build, ['buildImage'], 'build.buildImage');
      if (!start) continue;
      const legacyExecution = start.execution as HistoricalSimplifiedExecution | undefined;
      const legacyRelease = start.release as HistoricalSimplifiedRelease | undefined;
      const previousTargets = legacyRelease?.targets;
      if (
        !legacyExecution?.serverId &&
        !legacyExecution?.groupId &&
        legacyExecution?.location !== 'MANAGER' &&
        previousTargets?.serverIds?.length === 1 &&
        !previousTargets.groupIds?.length
      )
        start.execution = { ...legacyExecution, serverId: previousTargets.serverIds[0] };
      if (start.execution)
        remove(start.execution, ['location', 'groupId'], 'start.execution.serverId');
      if (start.release) {
        Reflect.deleteProperty(start.release, 'deployPath');
        remove(start.release, ['targets', 'reuseExecutionServer', 'contentPath'], 'start.release');
      }
      for (const source of start.sources ?? [])
        remove(source, ['parentDirectory', 'allowRefOverride'], 'start.sources');
    }
  }
  return { definition, review };
}

function writableCanvas(definition: GraphDefinition) {
  if (definition.canvas?.model !== 'FLOW_V2') throw new BadRequestException(unsupportedDraft);
  return definition.canvas;
}

function savedPublicationCanvas(json: string) {
  const { definition, review } = readStoredDraft(json);
  if (review) throw new GraphCompileError(review);
  return writableCanvas(definition);
}

function graphResponse(row: Selectable<Database['execution_graphs']>) {
  const { definition, review } = readStoredDraft(row.draft_json);
  return {
    id: row.id,
    projectId: row.project_id,
    revision: row.revision,
    publishedVersion: row.published_version,
    draft: withDraftCanvas(definition),
    ...(review && { draftReviewRequired: true }),
  };
}

@Injectable()
export class ExecutionGraphsService {
  constructor(
    private readonly database: DatabaseService,
    private readonly audit: AuditService,
    private readonly triggers: GraphTriggersService,
  ) {}

  private async graph(projectId: string, db = this.database.db) {
    if (projectId === operationProjectId) throw new NotFoundException('项目执行图不存在');
    const row = await db
      .selectFrom('execution_graphs')
      .selectAll()
      .where('project_id', '=', projectId)
      .executeTakeFirst();
    if (!row) throw new NotFoundException('项目执行图不存在');
    return row;
  }

  async get(projectId: string) {
    return graphResponse(await this.graph(projectId));
  }

  async expandTemplate(
    projectId: string,
    {
      templateId,
      artifactType,
      artifactDefinitionId,
      composeArtifactDefinitionId,
      model = 'FLOW_V2',
    }: ExpandGraphTemplateDto,
  ) {
    await requireProject(this.database.db, projectId);
    await this.graph(projectId);
    const artifact = artifactDefinitionId
      ? await requireArtifactDefinition(this.database.db, projectId, artifactDefinitionId)
      : undefined;
    if (artifact && artifact.kind !== (artifactType ?? 'DIRECTORY'))
      throw new BadRequestException('产物定义的类型与模板交付类型不一致');
    if (composeArtifactDefinitionId) {
      const compose = await requireArtifactDefinition(
        this.database.db,
        projectId,
        composeArtifactDefinitionId,
      );
      if (
        artifactType !== 'DOCKER_IMAGE' ||
        compose.kind !== 'FILE' ||
        !/\.ya?ml$/i.test(compose.relative_path ?? '')
      )
        throw new BadRequestException('Docker 模板须选择 YAML 文件产物作为 Compose 配置');
    }
    return expandGraphTemplate(
      templateId,
      artifactType,
      model,
      artifact,
      composeArtifactDefinitionId,
    );
  }

  private async lockDraft(tx: Transaction<Database>, projectId: string, expectedRevision: number) {
    // Serialize writers with project archival as well as other draft saves/publications.
    const live = await tx
      .updateTable('projects')
      .set((eb) => ({ updated_at: eb.ref('updated_at') }))
      .where('id', '=', projectId)
      .where('deleted_at', 'is', null)
      .returning('id')
      .executeTakeFirst();
    if (!live) throw new NotFoundException('项目不存在或已归档');
    const graph = await this.graph(projectId, tx);
    this.checkRevision(graph.revision, expectedRevision);
    return graph;
  }

  private checkRevision(revision: number, expectedRevision: number) {
    if (revision !== expectedRevision)
      throw new ConflictException('草稿已被其他操作更新，请刷新后核对修改');
  }

  private async validateReferences(
    tx: Kysely<Database>,
    projectId: string,
    definition: GraphDefinition,
  ) {
    const simplifiedFlows = definition.flows.filter(({ model }) => model === 'FLOW_V2');
    for (const flow of simplifiedFlows) {
      const start = flow.nodes.find(({ type }) => type === 'START')!;
      await this.validateArtifactDefinitions(tx, projectId, flow, start);
      const serverIds = fixedFlowServerIds(start.start?.execution);
      if (!serverIds.length) continue;
      const ready = await tx
        .selectFrom('servers as server')
        .innerJoin('credentials as ssh', 'ssh.id', 'server.credential_id')
        .select('server.host_key_fingerprint as fingerprint')
        .where('server.id', 'in', serverIds)
        .where('server.is_active', '=', 1)
        .where('server.host_key_fingerprint', 'is not', null)
        .where('ssh.status', '=', 'ACTIVE')
        .where('ssh.type', 'in', ['SSH_PASSWORD', 'SSH_KEY'])
        .execute();
      if (ready.length !== serverIds.length || ready.some(({ fingerprint }) => !fingerprint))
        throw new GraphCompileError({
          flowId: flow.id,
          nodeId: start.id,
          fieldId: 'start.execution.serverId',
          fieldSection: 'execution',
          message: `「${start.name}」 · 执行服务器需要有效的 SSH 凭据和已确认的主机指纹`,
        });
    }
    const reference = await unavailableReference(
      tx,
      projectId,
      graphResourceReferences(definition, {
        sourceId: projectId,
        state: 'RUNNABLE',
      }),
    );
    if (reference) {
      const flow = definition.flows.find(({ id }) => id === reference.flowId);
      const node = flow?.nodes.find(({ id }) => id === reference.nodeId);
      const path = [flow?.name, node?.name, reference.fieldId].filter(Boolean).join(' → ');
      throw new GraphCompileError({
        flowId: reference.flowId,
        nodeId: reference.nodeId,
        fieldId: reference.fieldId,
        message: (path ? path + ' · ' : '') + '引用的资源不存在、已停用或不属于当前项目',
      });
    }
    const ids = [
      ...new Set(
        simplifiedFlows.flatMap(({ nodes }) =>
          nodes.flatMap(
            ({ start }) =>
              start?.sources?.flatMap(({ repositoryId }) => (repositoryId ? [repositoryId] : [])) ??
              [],
          ),
        ),
      ),
    ];
    if (!ids.length) return;
    const rows = await tx
      .selectFrom('repositories')
      .select(['id', 'clone_url'])
      .where('project_id', '=', projectId)
      .where('id', 'in', ids)
      .execute();
    const urls = new Map(rows.map(({ id, clone_url }) => [id, clone_url]));
    for (const flow of simplifiedFlows) validateSimplifiedSourceDirectories(flow, urls);
  }

  async validate(
    projectId: string,
    definition: GraphDefinition,
  ): Promise<{ issues: GraphDiagnostic[] }> {
    await requireProject(this.database.db, projectId);
    if (definition.canvas?.model !== 'FLOW_V2') return { issues: [{ message: unsupportedDraft }] };
    const issues = canvasIssues(definition.canvas);
    if (issues.length) return { issues };
    try {
      const compiled = compileCanvas(definition.canvas, true);
      await this.validateReferences(this.database.db, projectId, compiled);
      const graph = await this.graph(projectId);
      await this.triggers.validatePublication(
        projectId,
        graph.id,
        (graph.published_version ?? 0) + 1,
        compiled,
      );
      return { issues: [] };
    } catch (error) {
      if (error instanceof GraphCompileError) return { issues: error.issues };
      throw error;
    }
  }

  private async validateArtifactDefinitions(
    db: Kysely<Database>,
    projectId: string,
    flow: GraphFlow,
    start: GraphNode,
  ) {
    const fail = (node: GraphNode, fieldId: string, message: string): never => {
      throw new GraphCompileError({
        flowId: flow.id,
        nodeId: node.id,
        fieldId,
        fieldSection: 'execution',
        message: `「${node.name}」 · ${message}`,
      });
    };
    const check = async (
      id: string,
      kinds: GraphArtifactType[],
      node: GraphNode,
      field: string,
      serviceId?: string,
    ) => {
      const artifact = await (
        serviceId
          ? assertArtifactDefinitionService(db, projectId, id, serviceId)
          : requireArtifactDefinition(db, projectId, id)
      ).catch((error: unknown) => {
        if (error instanceof HttpException) return fail(node, field, error.message);
        throw error;
      });
      if (!kinds.includes(artifact.kind)) fail(node, field, '所选产物的类型与该动作不匹配');
      if (artifact.kind === 'FILE' && !artifact.relative_path)
        fail(node, field, '请先在产物定义中填写文件的相对路径');
      return artifact;
    };
    const checkCompose = async (id: string, node: GraphNode, field: string, serviceId?: string) => {
      const artifact = await check(id, ['FILE'], node, field, serviceId);
      if (!/\.ya?ml$/i.test(artifact.relative_path ?? ''))
        fail(node, field, 'Compose 文件产物需要使用 .yml 或 .yaml 相对路径');
    };

    const release = start.start?.release;
    const deploy = flow.nodes.find(({ type }) =>
      ['DEPLOY_ARTIFACT', 'ROLLBACK_ARTIFACT'].includes(type),
    );
    const compose = deploy?.deploy?.method === 'COMPOSE';
    const existing = simplifiedUsesExistingArtifact(release);
    if (release?.artifactDefinitionId && deploy) {
      const field = 'start.release.artifactDefinitionId';
      await check(
        release.artifactDefinitionId,
        compose ? ['DOCKER_IMAGE'] : ['FILE', 'DIRECTORY'],
        start,
        field,
        release.serviceId,
      );
      if (release.artifactId) {
        const version = await db
          .selectFrom('artifacts')
          .select('id')
          .where('id', '=', release.artifactId)
          .where('project_id', '=', projectId)
          .where('artifact_definition_id', '=', release.artifactDefinitionId)
          .executeTakeFirst();
        if (!version) fail(start, 'start.release.artifactId', '固定版本不属于所选产物');
      }
    }
    const end = flow.nodes.find(({ type }) => type === 'END')!;
    const finish = simplifiedEffectiveFinish(flow.nodes, end.finish ?? {}, existing);
    if (release?.composeArtifactDefinitionId)
      await checkCompose(
        release.composeArtifactDefinitionId,
        start,
        'start.release.composeArtifactDefinitionId',
        release.serviceId,
      );
    for (const [index, id] of (finish.pathArtifactDefinitionIds ?? []).entries())
      await check(
        id,
        ['FILE', 'DIRECTORY'],
        end,
        `finish.pathArtifactDefinitionIds.${index}`,
        id === release?.pathArtifactDefinitionId ? release?.serviceId : undefined,
      );
    if (finish.workspaceDefinitionId)
      await check(
        finish.workspaceDefinitionId,
        ['DIRECTORY'],
        end,
        'finish.workspaceDefinitionId',
        deploy && !compose && !existing && !release?.pathArtifactDefinitionId
          ? release?.serviceId
          : undefined,
      );
    const deliveredImages =
      deploy && compose && !existing && release ? simplifiedReleaseImages(finish, release) : [];
    for (const [index, image] of (finish.images ?? []).entries()) {
      if (image.composeArtifactDefinitionId)
        await checkCompose(
          image.composeArtifactDefinitionId,
          end,
          `finish.images.${index}.composeArtifactDefinitionId`,
          deliveredImages.includes(image) ? release?.serviceId : undefined,
        );
      if (!image.artifactDefinitionId) continue;
      const field = `finish.images.${index}.artifactDefinitionId`;
      const artifact = await check(
        image.artifactDefinitionId,
        ['DOCKER_IMAGE'],
        end,
        field,
        deliveredImages.includes(image) ? release?.serviceId : undefined,
      );
      if (image.name !== artifact.slug)
        fail(end, field, '镜像登记标识与产物定义不一致，请重新选择');
    }
  }

  async save(projectId: string, input: SaveGraphDraftDto, userId: string) {
    return this.database.db.transaction().execute(async (tx) => {
      const graph = await this.lockDraft(tx, projectId, input.expectedRevision);
      const definition = compileCanvas(writableCanvas(input.definition), false);
      const row = await this.updateDraft(tx, graph, definition);
      await this.audit.record(
        userId,
        'execution_graph.save',
        'execution_graph',
        graph.id,
        { projectId, revision: row.revision },
        tx,
      );
      return graphResponse(row);
    });
  }

  private updateDraft(
    tx: Transaction<Database>,
    graph: Selectable<Database['execution_graphs']>,
    definition: GraphDefinition,
  ) {
    return tx
      .updateTable('execution_graphs')
      .set({
        draft_json: JSON.stringify(definition),
        revision: graph.revision + 1,
        updated_at: Date.now(),
      })
      .where('id', '=', graph.id)
      .returningAll()
      .executeTakeFirstOrThrow();
  }

  async publicationImpact(projectId: string, expectedRevision: number) {
    await requireProject(this.database.db, projectId);
    const graph = await this.graph(projectId);
    this.checkRevision(graph.revision, expectedRevision);
    const definition = compileCanvas(savedPublicationCanvas(graph.draft_json), true);
    const prior = graph.published_version
      ? (JSON.parse(
          (await this.publishedVersion(this.database.db, graph.id, graph.published_version))
            .definition_json,
        ) as GraphDefinition)
      : { flows: [] };
    const previous = new Map(prior.flows.map((flow) => [flow.id, flow] as const));
    const next = new Map(definition.flows.map((flow) => [flow.id, flow] as const));
    const rules = await this.database.db
      .selectFrom('execution_graph_triggers')
      .select(['flow_id', 'name', 'config_json'])
      .where('project_id', '=', projectId)
      .where('enabled', '=', 1)
      .orderBy('name')
      .execute();
    const changed = [...new Set([...next.keys(), ...previous.keys()])].flatMap((id) => {
      const before = previous.get(id);
      const after = next.get(id);
      if (JSON.stringify(before) === JSON.stringify(after)) return [];
      return [
        {
          id,
          name: (after ?? before)!.name,
          change: !before ? 'ADDED' : !after ? 'REMOVED' : 'CHANGED',
          triggers: rules
            .filter(
              (rule) => rule.flow_id === id || JSON.parse(rule.config_json).upstreamFlowId === id,
            )
            .map(({ name }) => name),
        },
      ];
    });
    return {
      revision: graph.revision,
      version: (graph.published_version ?? 0) + 1,
      flows: changed,
    };
  }

  async publish(projectId: string, expectedRevision: number, userId: string) {
    await requireProject(this.database.db, projectId);
    const candidate = await this.graph(projectId);
    this.checkRevision(candidate.revision, expectedRevision);
    const priorPublication = await this.database.db
      .selectFrom('execution_graph_versions')
      .select('version')
      .where('graph_id', '=', candidate.id)
      .where('source_revision', '=', expectedRevision)
      .executeTakeFirst();
    const definition = compileCanvas(savedPublicationCanvas(candidate.draft_json), true);
    const version = (candidate.published_version ?? 0) + 1;
    const triggerChecks = priorPublication
      ? []
      : await this.triggers.validatePublication(projectId, candidate.id, version, definition);
    return this.database.db.transaction().execute(async (tx) => {
      await lockProjectGraph(tx);
      const graph = await this.lockDraft(tx, projectId, expectedRevision);
      const existing = await tx
        .selectFrom('execution_graph_versions')
        .select('version')
        .where('graph_id', '=', graph.id)
        .where('source_revision', '=', expectedRevision)
        .executeTakeFirst();
      if (existing) return graphResponse(graph);
      if (candidate.published_version !== graph.published_version)
        throw new ConflictException('已发布版本已变化，请重新校验后发布');
      const now = Date.now();
      await this.validateReferences(tx, projectId, definition);
      await this.triggers.followPublication(tx, projectId, version, definition, triggerChecks);
      await tx
        .insertInto('execution_graph_versions')
        .values({
          id: randomUUID(),
          graph_id: graph.id,
          version,
          source_revision: expectedRevision,
          definition_json: JSON.stringify(definition),
          created_at: now,
          created_by: userId,
        })
        .execute();
      const row = await tx
        .updateTable('execution_graphs')
        .set({ published_version: version, updated_at: now })
        .where('id', '=', graph.id)
        .returningAll()
        .executeTakeFirstOrThrow();
      await this.audit.record(
        userId,
        'execution_graph.publish',
        'execution_graph',
        graph.id,
        { projectId, version, revision: expectedRevision },
        tx,
      );
      return graphResponse(row);
    });
  }

  async versions(projectId: string) {
    const graph = await this.graph(projectId);
    return this.database.db
      .selectFrom('execution_graph_versions')
      .select([
        'version',
        'source_revision as sourceRevision',
        'created_at as createdAt',
        'created_by as createdBy',
        'retired_at as retiredAt',
      ])
      .where('graph_id', '=', graph.id)
      .where('operation_plan_version_id', 'is', null)
      .orderBy('version', 'desc')
      .execute();
  }

  async version(projectId: string, version: number) {
    const graph = await this.graph(projectId);
    const row = await this.publishedVersion(this.database.db, graph.id, version);
    return {
      version: row.version,
      sourceRevision: row.source_revision,
      createdAt: row.created_at,
      createdBy: row.created_by,
      retiredAt: row.retired_at,
      definition: JSON.parse(row.definition_json) as GraphDefinition,
    };
  }

  async restore(projectId: string, version: number, expectedRevision: number, userId: string) {
    return this.database.db.transaction().execute(async (tx) => {
      const graph = await this.lockDraft(tx, projectId, expectedRevision);
      const published = await this.publishedVersion(tx, graph.id, version);
      const definition = compileCanvas(savedPublicationCanvas(published.definition_json), true);
      await this.validateReferences(tx, projectId, definition);
      const row = await this.updateDraft(tx, graph, definition);
      await this.audit.record(
        userId,
        'execution_graph.restore',
        'execution_graph',
        graph.id,
        { projectId, version, revision: row.revision },
        tx,
      );
      return graphResponse(row);
    });
  }

  async retire(projectId: string, version: number, userId: string) {
    return this.database.db.transaction().execute(async (tx) => {
      await lockProjectGraph(tx);
      await requireProject(tx, projectId);
      const graph = await this.graph(projectId, tx);
      const published = await this.publishedVersion(tx, graph.id, version);
      if (published.retired_at !== null) return { version, retiredAt: published.retired_at };
      if (graph.published_version === version)
        throw new ConflictException('请先发布替代版本，再停用当前发布版本');
      const trigger = await tx
        .selectFrom('execution_graph_triggers')
        .select('name')
        .where('project_id', '=', projectId)
        .where('version', '=', version)
        .where('enabled', '=', 1)
        .executeTakeFirst();
      if (trigger) throw new ConflictException(`请先停用该版本的触发器「${trigger.name}」`);
      const pending = await tx
        .selectFrom('execution_graph_trigger_events as event')
        .innerJoin('execution_graph_triggers as rule', 'rule.id', 'event.trigger_id')
        .select('event.id')
        .where('rule.project_id', '=', projectId)
        .where('event.graph_version', '=', version)
        .where('event.status', '=', 'PENDING')
        .executeTakeFirst();
      if (pending) throw new ConflictException('该版本仍有已接收的触发事件，请等待派发完成');
      const retiredAt = Date.now();
      await tx
        .updateTable('execution_graph_versions')
        .set({ retired_at: retiredAt })
        .where('id', '=', published.id)
        .execute();
      await this.audit.record(
        userId,
        'execution_graph.retire',
        'execution_graph',
        graph.id,
        { projectId, version },
        tx,
      );
      return { version, retiredAt };
    });
  }

  private async publishedVersion(db: Kysely<Database>, graphId: string, version: number) {
    const row = await db
      .selectFrom('execution_graph_versions')
      .selectAll()
      .where('graph_id', '=', graphId)
      .where('version', '=', version)
      .where('operation_plan_version_id', 'is', null)
      .executeTakeFirst();
    if (!row) throw new NotFoundException('执行图发布版本不存在');
    return row;
  }
}
