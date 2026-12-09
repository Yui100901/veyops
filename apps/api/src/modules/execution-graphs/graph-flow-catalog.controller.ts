import { BadRequestException, Controller, Get, ParseUUIDPipe, Query } from '@nestjs/common';
import { isUUID } from 'class-validator';
import { sql } from 'kysely';
import { DatabaseService } from '../../core/database/database.service';
import type { GraphDefinition } from './execution-graph-definition';
import { operationProjectId } from '../projects/project-guards';
import { flowStart } from './graph-run-bindings';
import { simplifiedWorkspaceInput } from './simplified-flow-definition';

type GraphState = {
  id: string;
  graphId: string;
  revision: number;
  published_version: number | null;
  source_revision: number | null;
  retired_at: number | null;
};

function summarize(project: GraphState & { draft_json: string; definition_json: string | null }) {
  const draft = JSON.parse(project.draft_json) as GraphDefinition;
  const current =
    project.definition_json && project.retired_at === null
      ? (JSON.parse(project.definition_json) as GraphDefinition)
      : undefined;
  const draftCanvas = draft.canvas?.model === 'FLOW_V2' ? draft.canvas : undefined;
  const currentFlows = current?.canvas?.model === 'FLOW_V2' ? current.flows : [];
  const hasDraftChanges = Boolean(
    draftCanvas &&
    (current ? project.source_revision !== project.revision : draftCanvas.nodes.length),
  );
  const notes = new Map<
    string,
    {
      id: string;
      name: string;
      serviceIds: string[];
      inDraft: boolean;
      version?: number;
      hasRuntimeInputs?: boolean;
      needsArtifactInput?: boolean;
      supportsWorkspaceInput?: boolean;
      needsWorkspaceInput?: boolean;
    }
  >();
  for (const node of draftCanvas?.nodes ?? []) {
    if (node.type === 'START') {
      const serviceId = node.start?.release?.serviceId;
      notes.set(node.id, {
        id: node.id,
        name: node.name,
        serviceIds: serviceId ? [serviceId] : [],
        inDraft: true,
      });
    }
  }
  for (const flow of currentFlows) {
    if (flow.model !== 'FLOW_V2') continue;
    const start = flowStart(flow).start;
    const serviceId = start?.release?.serviceId;
    const requiresArtifact = start?.release?.artifactSource === 'RUN_PARAMETER';
    const artifactOverride = Boolean(start?.release?.allowArtifactOverride);
    const workspace = simplifiedWorkspaceInput(flow);
    notes.set(flow.id, {
      id: flow.id,
      name: flow.name,
      serviceIds: serviceId ? [serviceId] : [],
      version: project.published_version!,
      inDraft: notes.has(flow.id),
      hasRuntimeInputs: Boolean(
        requiresArtifact ||
        artifactOverride ||
        workspace?.required ||
        start?.variables?.some(
          ({ allowOverride, credentialId }) => allowOverride && !credentialId,
        ) ||
        flow.nodes.some(
          ({ type, condition, branch, switch: choice }) =>
            (type === 'CONDITION' || type === 'SWITCH') &&
            !(condition ?? branch ?? choice)?.parameterKey,
        ),
      ),
      needsArtifactInput:
        requiresArtifact || (artifactOverride && Boolean(start?.release?.useUpstreamArtifact)),
      supportsWorkspaceInput: Boolean(workspace),
      needsWorkspaceInput: Boolean(workspace?.required),
    });
  }
  return {
    hasDraftChanges,
    flows: [...notes.values()],
    revision: project.revision,
    sourceRevision: project.source_revision,
  };
}

function stateKey(project: GraphState) {
  return [
    project.graphId,
    project.revision,
    project.published_version,
    project.source_revision,
    project.retired_at,
  ].join(':');
}

@Controller('delivery-flows')
export class GraphFlowCatalogController {
  private readonly summaries = new Map<string, ReturnType<typeof summarize>>();

  constructor(private readonly database: DatabaseService) {}

  @Get()
  async list(
    @Query('projectId', new ParseUUIDPipe({ optional: true })) projectId?: string,
    @Query('projectIds') projectIds?: string,
  ) {
    let selected = projectId ? [projectId] : undefined;
    if (projectIds !== undefined) {
      if (projectId || typeof projectIds !== 'string')
        throw new BadRequestException('请使用一种项目筛选方式');
      const ids = projectIds.split(',');
      if (ids.length > 50 || ids.some((id) => !isUUID(id)))
        throw new BadRequestException('请选择 1 至 50 个有效项目');
      selected = [...new Set(ids.map((id) => id.toLowerCase()))];
    }
    const db = this.database.db;
    const graphQuery = db
      .selectFrom('projects as project')
      .innerJoin('execution_graphs as graph', 'graph.project_id', 'project.id')
      .leftJoin('execution_graph_versions as version', (join) =>
        join
          .onRef('version.graph_id', '=', 'graph.id')
          .onRef('version.version', '=', 'graph.published_version'),
      )
      .where('project.deleted_at', 'is', null)
      .where('project.id', '!=', operationProjectId)
      .select([
        'project.id',
        'project.name',
        'graph.id as graphId',
        'graph.published_version',
        'graph.revision',
        'version.retired_at',
        'version.source_revision',
      ]);
    const projects = await graphQuery
      .$if(!!selected, (query) => query.where('project.id', 'in', selected!))
      .orderBy('project.name')
      .orderBy('project.id')
      .execute();
    if (!projects.length) return [];
    const ids = projects.map(({ id }) => id);
    const summaries = new Map<string, ReturnType<typeof summarize>>();
    const missing: string[] = [];
    for (const project of projects) {
      const key = stateKey(project);
      const hit = this.summaries.get(key);
      if (hit) {
        this.summaries.delete(key);
        this.summaries.set(key, hit);
        summaries.set(project.id, hit);
      } else {
        missing.push(project.id);
      }
    }
    if (missing.length) {
      const documents = await graphQuery
        .where('project.id', 'in', missing)
        .select(['graph.draft_json', 'version.definition_json'])
        .execute();
      for (const document of documents) {
        const summary = summarize(document);
        summaries.set(document.id, summary);
        this.summaries.set(stateKey(document), summary);
        if (this.summaries.size > 256) this.summaries.delete(this.summaries.keys().next().value!);
      }
    }
    const flows = [...summaries].flatMap(([project, summary]) =>
      summary.flows.map(({ id: flow }) => ({ project, flow })),
    );
    const [services, rules, latest] = await Promise.all([
      db
        .selectFrom('services')
        .where('project_id', 'in', ids)
        .where('archived_at', 'is', null)
        .select(['id', 'name', 'project_id'])
        .execute(),
      db
        .selectFrom('execution_graph_triggers')
        .where('project_id', 'in', ids)
        .where('enabled', '=', 1)
        .select(['project_id', 'flow_id', 'kind', 'config_json'])
        .execute(),
      this.latestRuns(flows),
    ]);
    const names = new Map(services.map(({ id, name }) => [id, name]));
    const key = (project: string, flow: string) => project + ':' + flow;
    const events = new Map<string, string[]>();
    for (const rule of rules) {
      const id = key(rule.project_id, rule.flow_id);
      const kind =
        rule.kind === 'CRON' && JSON.parse(rule.config_json).cronMode === 'POLL'
          ? 'POLL'
          : rule.kind;
      events.set(id, [...(events.get(id) ?? []), kind]);
    }
    const history = new Map(
      latest.map((run) => [
        key(run.project_id, run.flow_id),
        {
          id: run.id,
          status: run.status,
          createdAt: run.created_at,
        },
      ]),
    );
    return projects.flatMap((project) => {
      const summary = summaries.get(project.id);
      if (!summary) return [];
      return {
        projectId: project.id,
        projectName: project.name,
        hasDraftChanges: summary.hasDraftChanges,
        flows: summary.flows.map((flow) => {
          const serviceIds = flow.serviceIds.filter((id) => names.has(id));
          const serviceId = serviceIds.length === 1 ? serviceIds[0] : undefined;
          return {
            ...flow,
            serviceIds,
            serviceId,
            serviceName: serviceId ? names.get(serviceId) : undefined,
            serviceNames: serviceIds.map((id) => names.get(id)!),
            hasDraftChanges: !flow.version || summary.sourceRevision !== summary.revision,
            triggerKinds: [...new Set(events.get(key(project.id, flow.id)) ?? [])],
            latestRun: history.get(key(project.id, flow.id)),
          };
        }),
      };
    });
  }

  private async latestRuns(flows: { project: string; flow: string }[]) {
    if (!flows.length) return [];
    const encoded = JSON.stringify(flows);
    const entries =
      this.database.client === 'postgres'
        ? sql`select project, flow from json_to_recordset(${encoded}::json) as entry(project text, flow text)`
        : sql`select json_extract(value,'$.project') as project, json_extract(value,'$.flow') as flow from json_each(${encoded})`;
    // One indexed top-1 probe per visible flow, regardless of historical run count.
    const topRun = sql`
      from execution_flow_runs run
      join execution_graph_versions source on source.graph_id = run.graph_id and source.version = run.version
      where run.project_id = requested.project and run.flow_id = requested.flow
        and run.parent_run_id is null and run.deleted_at is null and source.operation_plan_version_id is null
      order by run.created_at desc, run.id desc limit 1`;
    const latest =
      this.database.client === 'postgres'
        ? sql`cross join lateral (select run.project_id, run.flow_id, run.id, run.status, run.created_at ${topRun}) latest`
        : sql`join execution_flow_runs latest on latest.id = (select run.id ${topRun})`;
    const result = await sql<{
      project_id: string;
      flow_id: string;
      id: string;
      status: string;
      created_at: number;
    }>`
      select latest.project_id, latest.flow_id, latest.id, latest.status, latest.created_at
      from (${entries}) requested
      ${latest}
    `.execute(this.database.db);
    return result.rows;
  }
}
