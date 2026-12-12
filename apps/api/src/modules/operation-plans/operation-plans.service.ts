import { recordMonitorResponse, verifyEventTargets } from '../service-logs/monitor-response';
import {
  BadRequestException,
  ConflictException,
  Injectable,
  NotFoundException,
  OnModuleInit,
} from '@nestjs/common';
import { randomUUID } from 'node:crypto';
import { DatabaseService } from '../../core/database/database.service';
import { TasksService } from '../tasks/tasks.service';
import { TaskHandlerRegistry } from '../tasks/task-handler.registry';
import { MultiTargetExecutor } from '../../infrastructure/ssh/multi-target.executor';
import { TargetResolver } from '../command-center/target-resolver.service';
import { CreatePlanDto, RunPlanDto } from './operation-plan.dto';
import type { CreateTaskInput, ExecutionStep } from '../tasks/tasks.types';
import {
  CommandParameterDto,
  parameterEnvironment,
  resolveCommandParameters,
  validateParameterDefinitions,
} from '../command-center/command-parameters';
import { seedPlanTemplates } from './plan-templates';
import {
  legacyOperationChain,
  legacyOperationSteps,
  validateOperationChain,
  type OperationChain,
} from './operation-chain';
import { AuditService } from '../audit/audit.service';
import { SystemSettingsService } from '../system/system-settings.service';
import type { Selectable, Transaction } from 'kysely';
import type { Database, OperationPlansTable } from '../../core/database/schema';
import { compileCanvas } from '../execution-graphs/execution-graph-canvas';
import type { GraphCanvas } from '../execution-graphs/execution-graph-definition';
import { GraphRunnerService } from '../execution-graphs/graph-runner.service';
import { GraphCompileError } from '../execution-graphs/graph-fields';
import { simplifiedEnvironmentEntries } from '../execution-graphs/simplified-flow-definition';
import { requireProject } from '../projects/project-guards';
import { operationPlanCanvas } from './operation-plan-canvas';

interface PlanDefinition {
  steps: ExecutionStep[];
  preChecks?: ExecutionStep[];
  postChecks?: ExecutionStep[];
  parameters?: CommandParameterDto[];
  name?: string;
  description?: string;
  category?: string;
  osRequirements?: string;
  chain?: OperationChain;
  canvas?: GraphCanvas;
  projectId?: string;
  entryStartId?: string;
}

function planDefinition(input: CreatePlanDto) {
  const hasSteps = Boolean(
    input.steps?.length || input.preChecks?.length || input.postChecks?.length,
  );
  if ((input.canvas && (input.chain || hasSteps)) || (input.chain && hasSteps))
    throw new BadRequestException('请选择一种运维方案定义');
  if (!input.canvas && !input.chain && !input.steps?.length)
    throw new BadRequestException('运维方案缺少执行链');
  let entryStartId: string | undefined;
  if (input.canvas) {
    if (input.canvas.model !== 'FLOW_V2') throw new BadRequestException('请选择项目执行图格式');
    let compiled;
    try {
      compiled = compileCanvas(input.canvas, true);
    } catch (error) {
      if (error instanceof GraphCompileError)
        throw new BadRequestException({
          message: error.message,
          details: { issues: error.issues },
        });
      throw error;
    }
    entryStartId = input.entryStartId ?? compiled.flows[0]?.id;
    const flow = compiled.flows.find(({ id }) => id === entryStartId);
    if (!flow) throw new BadRequestException('请选择运维方案的开始节点');
    if (
      !input.projectId &&
      compiled.flows.some(({ nodes }) =>
        nodes.some(
          ({ start }) =>
            start?.sources?.some(({ repositoryId }) => repositoryId) ||
            simplifiedEnvironmentEntries(start).some(({ kind }) => kind === 'SET') ||
            start?.release?.serviceId ||
            start?.release?.artifactId,
        ),
      )
    )
      throw new BadRequestException('使用仓库、变量集或项目服务执行时，请选择所属项目');
  } else if (input.projectId || input.entryStartId) {
    throw new BadRequestException('项目和开始节点只用于公共执行图');
  }
  return {
    name: input.name,
    description: input.description,
    category: input.category,
    osRequirements: input.osRequirements ?? '',
    steps: input.steps ?? [],
    preChecks: input.preChecks ?? [],
    postChecks: input.postChecks ?? [],
    parameters: validateParameterDefinitions(input.parameters ?? []),
    ...(input.chain && { chain: validateOperationChain(input.chain) }),
    ...(input.canvas && { canvas: input.canvas, projectId: input.projectId, entryStartId }),
  };
}

function readPlanDefinition(json: string | null) {
  const definition = (json ? JSON.parse(json) : { steps: [] }) as PlanDefinition;
  return {
    ...definition,
    preChecks: definition.preChecks ?? [],
    postChecks: definition.postChecks ?? [],
    parameters: definition.parameters ?? [],
    osRequirements: definition.osRequirements ?? '',
  };
}

function runtimeParameters(definition: PlanDefinition) {
  const legacy = definition.parameters ?? [];
  const variables =
    definition.canvas?.nodes.find(({ id }) => id === definition.entryStartId)?.start?.variables ??
    [];
  const legacyKeys = new Set(legacy.map(({ name }) => `OP_PARAM_${name}`));
  return [
    ...legacy,
    ...variables
      .filter(
        ({ key, credentialId, allowOverride }) =>
          allowOverride && !credentialId && !legacyKeys.has(key),
      )
      .map(({ key, value }) => ({
        name: `var:${key}`,
        type: 'STRING' as const,
        defaultValue: value ?? '',
      })),
  ];
}

function presentDefinition(definition: PlanDefinition) {
  const canvas = operationPlanCanvas(definition);
  return {
    ...definition,
    canvas,
    entryStartId: definition.entryStartId ?? canvas.endpoints[0]?.startId,
    sharedExecution: Boolean(definition.canvas),
    parameters: runtimeParameters(definition),
    legacyParameters: definition.parameters ?? [],
    ...(definition.canvas ? {} : { chain: definition.chain ?? legacyOperationChain(definition) }),
  };
}

function presentPlan(plan: Selectable<OperationPlansTable>, definition: PlanDefinition) {
  return {
    ...presentDefinition(definition),
    id: plan.id,
    name: plan.name,
    description: plan.description,
    category: plan.category,
    currentVersion: plan.current_version,
    version: plan.current_version,
    enabled: plan.enabled === 1,
    createdAt: plan.created_at,
  };
}

@Injectable()
export class OperationPlansService implements OnModuleInit {
  constructor(
    private readonly database: DatabaseService,
    private readonly tasks: TasksService,
    private readonly registry: TaskHandlerRegistry,
    private readonly executor: MultiTargetExecutor,
    private readonly targets: TargetResolver,
    private readonly audit: AuditService,
    private readonly settings: SystemSettingsService,
    private readonly graphs: GraphRunnerService,
  ) {}
  async onModuleInit() {
    this.registry.register({
      type: 'OPERATION_PLAN',
      execute: (task, context) => this.executor.execute(task, context),
    });
    const admin = await this.database.db
      .selectFrom('users')
      .select('id')
      .where('role', '=', 'ADMIN')
      .where('status', '=', 'ACTIVE')
      .executeTakeFirst();
    if (admin) await seedPlanTemplates(this.database.db, admin.id);
  }
  compileSharedPlan(input: CreatePlanDto) {
    const { entryStartId } = planDefinition(input);
    if (!entryStartId) throw new BadRequestException('请选择公共执行图');
    return { entryStartId };
  }
  async list() {
    const plans = await this.database.db
      .selectFrom('operation_plans')
      .leftJoin('operation_plan_versions as version', (join) =>
        join
          .onRef('version.plan_id', '=', 'operation_plans.id')
          .onRef('version.version', '=', 'operation_plans.current_version'),
      )
      .selectAll('operation_plans')
      .select('version.definition_json')
      .where('operation_plans.enabled', '=', 1)
      .orderBy('operation_plans.created_at', 'desc')
      .execute();
    return plans.map((plan) => presentPlan(plan, readPlanDefinition(plan.definition_json)));
  }
  async listForActiveProjects() {
    const plans = await this.list();
    if (!plans.some(({ projectId }) => projectId)) return plans;
    const active = new Set(
      (
        await this.database.db
          .selectFrom('projects')
          .select('id')
          .where('deleted_at', 'is', null)
          .execute()
      ).map(({ id }) => id),
    );
    return plans.filter(({ projectId }) => !projectId || active.has(projectId));
  }
  async create(input: CreatePlanDto, userId: string) {
    const id = randomUUID();
    const now = Date.now();
    const definition = planDefinition(input);
    const plan = await this.database.db.transaction().execute(async (tx) => {
      if (definition.projectId) await requireProject(tx, definition.projectId);
      const created = await tx
        .insertInto('operation_plans')
        .values({
          id,
          name: input.name,
          description: input.description,
          category: input.category,
          created_by: userId,
          created_at: now,
          updated_at: now,
        })
        .returningAll()
        .executeTakeFirstOrThrow();
      await tx
        .insertInto('operation_plan_versions')
        .values({
          id: randomUUID(),
          plan_id: id,
          version: 1,
          schema_version: definition.canvas ? 3 : 2,
          definition_json: JSON.stringify(definition),
          created_by: userId,
          created_at: now,
        })
        .execute();
      return created;
    });
    await this.audit.record(userId, 'operation_plan.create', 'operation_plan', id);
    return presentPlan(plan, definition);
  }
  async update(id: string, input: CreatePlanDto, userId: string) {
    const now = Date.now();
    const definition = planDefinition(input);
    const plan = await this.database.db.transaction().execute(async (tx) => {
      if (definition.projectId) await requireProject(tx, definition.projectId);
      const updated = await tx
        .updateTable('operation_plans')
        .set((eb) => ({
          name: input.name,
          description: input.description,
          category: input.category,
          current_version: eb('current_version', '+', 1),
          updated_at: now,
        }))
        .where('id', '=', id)
        .where('enabled', '=', 1)
        .returningAll()
        .executeTakeFirst();
      if (!updated) throw new NotFoundException('运维方案不存在');
      await tx
        .insertInto('operation_plan_versions')
        .values({
          id: randomUUID(),
          plan_id: id,
          version: updated.current_version,
          schema_version: definition.canvas ? 3 : 2,
          definition_json: JSON.stringify(definition),
          created_by: userId,
          created_at: now,
        })
        .execute();
      return updated;
    });
    await this.audit.record(userId, 'operation_plan.update', 'operation_plan', id);
    return presentPlan(plan, definition);
  }
  async remove(id: string, userId: string) {
    const plan = await this.database.db
      .updateTable('operation_plans')
      .set({ enabled: 0, updated_at: Date.now() })
      .where('id', '=', id)
      .where('enabled', '=', 1)
      .returning('id')
      .executeTakeFirst();
    if (!plan) throw new NotFoundException('运维方案不存在');
    await this.audit.record(userId, 'operation_plan.archive', 'operation_plan', id);
    return { id };
  }
  async versions(id: string) {
    const plan = await this.database.db
      .selectFrom('operation_plans')
      .select('id')
      .where('id', '=', id)
      .executeTakeFirst();
    if (!plan) throw new NotFoundException('运维方案不存在');
    return (
      await this.database.db
        .selectFrom('operation_plan_versions')
        .selectAll()
        .where('plan_id', '=', id)
        .orderBy('version', 'desc')
        .execute()
    ).map((row) => {
      const definition = readPlanDefinition(row.definition_json);
      return {
        id: row.id,
        version: row.version,
        createdAt: row.created_at,
        ...presentDefinition(definition),
      };
    });
  }
  async prepareRun(id: string, input: RunPlanDto, userId: string) {
    const plan = await this.database.db
      .selectFrom('operation_plans')
      .selectAll()
      .where('id', '=', id)
      .executeTakeFirst();
    if (!plan) throw new NotFoundException('运维方案不存在');
    if (!plan.enabled) throw new BadRequestException('运维方案已禁用');
    const version = await this.database.db
      .selectFrom('operation_plan_versions')
      .selectAll()
      .where('plan_id', '=', id)
      .where('version', '=', input.version ?? plan.current_version)
      .executeTakeFirst();
    if (!version) throw new NotFoundException('方案版本不存在');
    const definition = readPlanDefinition(version.definition_json);
    const targets = await this.targets.resolveForExecution(input);
    if (input.monitorEventId)
      await verifyEventTargets(
        this.database.db,
        input.monitorEventId,
        targets.map((t) => t.id),
      );
    const supplied = input.parameters ?? {};
    const shared = Boolean(definition.canvas);
    const environment = shared ? '' : parameterEnvironment(definition.parameters, supplied);
    const steps = (
      definition.canvas ? graphCommandReview(definition.canvas) : legacyOperationSteps(definition)
    ).map((step) => ({
      ...step,
      command: environment + step.command,
    }));
    const operationChain = definition.chain && {
      ...definition.chain,
      nodes: definition.chain.nodes.map((node) =>
        node.type === 'COMMAND' ? { ...node, command: environment + node.command } : node,
      ),
    };
    const scope = await this.targets.executionScope(input);
    const defaults = await this.settings.get(scope?.projectId);
    const execution: CreateTaskInput = {
      type: 'OPERATION_PLAN',
      name: `${definition.name ?? plan.name} · v${version.version}`,
      operationPlanVersionId: version.id,
      scope,
      payload: {
        targets,
        steps,
        ...(operationChain && { operationChain }),
        strategy: input.strategy,
        maxParallel: input.maxParallel ?? defaults.defaultMaxParallelTargets,
        failurePolicy: input.failurePolicy ?? defaults.defaultOperationFailurePolicy,
        timeout: input.timeout ?? defaults.defaultOperationTimeoutSeconds,
      },
    };
    let graph: Awaited<ReturnType<GraphRunnerService['prepareOperationBatch']>> | undefined;
    if (definition.canvas) {
      const legacyNames = new Set(definition.parameters.map(({ name }) => name));
      const legacyValues = resolveCommandParameters(
        definition.parameters,
        Object.fromEntries(Object.entries(supplied).filter(([key]) => legacyNames.has(key))),
      );
      const parameters = {
        ...Object.fromEntries(Object.entries(supplied).filter(([key]) => !legacyNames.has(key))),
        ...Object.fromEntries(
          Object.entries(legacyValues).map(([name, val]) => [`var:OP_PARAM_${name}`, val]),
        ),
      };
      graph = await this.graphs.prepareOperationBatch(
        {
          operationPlanVersionId: version.id,
          projectId: definition.projectId,
          entryStartId: definition.entryStartId!,
          definition: compileCanvas(definition.canvas, true),
          serverIds: targets.map(({ id }) => id),
          parameters,
        },
        userId,
      );
    }
    return {
      input: execution,
      planRevision: plan.current_version,
      version: version.version,
      graph,
      confirmSavedSelection: (tx: Transaction<Database>) =>
        this.targets.confirmSavedSelection(tx, input, input.expectedTargetHash),
      beforeInsert: async (tx: Transaction<Database>) => {
        if (input.monitorEventId)
          await verifyEventTargets(
            tx,
            input.monitorEventId,
            targets.map((t) => t.id),
          );
        const active = await tx
          .updateTable('operation_plans')
          .set((eb) => ({ enabled: eb.ref('enabled') }))
          .where('id', '=', id)
          .where('enabled', '=', 1)
          .returning(['id', 'current_version'])
          .executeTakeFirst();
        if (!active) throw new BadRequestException('运维方案已禁用');
        if (
          input.expectedPlanRevision !== undefined &&
          active.current_version !== input.expectedPlanRevision
        )
          throw new ConflictException('方案版本已变化，请重新预览');
      },
    };
  }

  async preview(id: string, input: RunPlanDto, userId: string) {
    const prepared = await this.prepareRun(id, input, userId);
    return {
      version: prepared.version,
      planRevision: prepared.planRevision,
      ...(prepared.graph ? { graph: prepared.graph.preview } : {}),
    };
  }

  async enqueueGraphWithin(
    tx: Transaction<Database>,
    prepared: NonNullable<Awaited<ReturnType<OperationPlansService['prepareRun']>>['graph']>,
    userId: string,
    idempotencyKey: string,
  ) {
    return this.graphs.enqueueOperationBatchWithin(tx, prepared, userId, idempotencyKey);
  }

  async run(
    id: string,
    input: RunPlanDto,
    userId: string,
    repair?: import('../tasks/tasks.types').AiRepairOrigin,
  ) {
    const execution = await this.prepareRun(id, input, userId);
    if (execution.graph) {
      if (repair) throw new BadRequestException('故障修复使用原有受保护的内置方案版本');
      if (
        execution.graph.configurationHash !== input.expectedConfigurationHash ||
        !input.idempotencyKey
      )
        throw new ConflictException('请重新预览并确认运维执行图');
      const graph = execution.graph;
      const result = await this.database.db.transaction().execute(async (tx) => {
        await execution.beforeInsert(tx);
        const result = await this.graphs.enqueueOperationBatchWithin(
          tx,
          graph,
          userId,
          input.idempotencyKey!,
          execution.confirmSavedSelection,
        );
        if (input.monitorEventId) {
          await verifyEventTargets(
            tx,
            input.monitorEventId,
            result.runs.map((r) => r.serverId),
          );
          for (const run of result.runs)
            await recordMonitorResponse(tx, input.monitorEventId, id, { runId: run.runId });
        }
        await this.audit.record(
          userId,
          'operation_plan.run',
          'operation_plan',
          id,
          { version: execution.version, runIds: result.runs.map(({ runId }) => runId) },
          tx,
        );
        return result;
      });
      await this.graphs.advanceOperationBatch(result);
      return { kind: 'EXECUTION_GRAPH' as const, ...result };
    }
    return this.runTask(id, execution, userId, repair, input.monitorEventId);
  }

  async runProtected(
    id: string,
    input: RunPlanDto,
    userId: string,
    repair?: import('../tasks/tasks.types').AiRepairOrigin,
  ) {
    const execution = await this.prepareRun(id, input, userId);
    if (execution.graph) throw new BadRequestException('故障修复使用原有受保护的内置方案版本');
    return this.runTask(id, execution, userId, repair);
  }

  private async runTask(
    id: string,
    execution: Awaited<ReturnType<OperationPlansService['prepareRun']>>,
    userId: string,
    repair?: import('../tasks/tasks.types').AiRepairOrigin,
    eventId?: string,
  ) {
    if (repair) {
      const source = await this.database.db
        .selectFrom('tasks')
        .select(['project_id', 'service_id', 'environment_id'])
        .where('id', '=', repair.taskId)
        .executeTakeFirstOrThrow();
      if (!source.project_id || !source.service_id || !source.environment_id)
        throw new BadRequestException('故障来源缺少服务环境');
      execution.input.scope = {
        projectId: source.project_id,
        serviceId: source.service_id,
        environmentId: source.environment_id,
      };
      execution.input.payload.aiRepair = repair;
      execution.input.idempotencyKey = 'ai-repair:' + repair.taskId;
    }
    const task = await this.tasks.create(
      execution.input,
      userId,
      async (tx) => {
        await execution.confirmSavedSelection(tx);
        await execution.beforeInsert(tx);
      },
      repair
        ? async (tx, taskId) => {
            const incident = await tx
              .updateTable('ai_failure_incidents')
              .set({ status: 'REPAIRING', repair_task_id: taskId, updated_at: Date.now() })
              .where('task_id', '=', repair.taskId)
              .where('proposal_id', '=', repair.proposalId)
              .where('status', '=', 'AWAITING_APPROVAL')
              .returning('task_id')
              .executeTakeFirst();
            if (!incident) throw new BadRequestException('故障提案已失效');
            await this.audit.record(
              userId,
              'ai.failure.repair',
              'task',
              repair.taskId,
              { repairTaskId: taskId, proposalId: repair.proposalId, automatic: repair.automatic },
              tx,
            );
          }
        : eventId
          ? (tx, taskId) => recordMonitorResponse(tx, eventId, id, { taskId })
          : undefined,
    );
    await this.audit.record(userId, 'operation_plan.run', 'task', task.id, {
      planId: id,
      version: execution.version,
    });
    return task;
  }
}

function graphCommandReview(canvas: GraphCanvas): ExecutionStep[] {
  return canvas.nodes.flatMap(({ name, shell, build, deploy, healthCheck }) =>
    [
      shell?.command,
      build?.installCommand,
      build?.buildCommand,
      deploy?.stopCommand,
      deploy?.startCommand,
      healthCheck?.command,
    ]
      .filter((command): command is string => Boolean(command))
      .map((command) => ({ name, command })),
  );
}
