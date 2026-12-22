import { useStepCatalog } from '../StepProvider';
import { ParameterControl, needsParameter } from '../EntryParameters';
import { useEffect, useRef, useState } from 'react';
import { AlertCircle, Play } from 'lucide-react';
import { batchHref } from './ReleaseBatch';
import { ApiError, message, post, type ExecutionPlanIssue } from '../../../api';
import { ErrorBanner, Field } from '../../../components';
import type { ProjectDetail } from '../../../models';
import { BatchTargetPicker, useBatchTargetResources } from '../../operations/CompactTargetPicker';
import {
  GraphFieldValue,
  useProjectEnvironmentSets,
  type FieldScope,
} from '../editor/ExecutionGraphFields';
import { GraphFieldCreateActions, repeatedResourceTypes } from '../editor/GraphFieldCreateActions';
import { GraphServiceLogHint } from '../GraphServiceLogHint';
import { ExecutionPlan, ExecutionPlanChanges, type Preview } from './ExecutionGraphPreview';
import { ExecutionGraphRepairLinks, runParameterFields } from './ExecutionGraphRepairLinks';
import { GraphRunResults, planIssueLabels, repairKind } from './ExecutionGraphRunEvidence';
import { ExecutionGraphStartStatus } from './ExecutionGraphStartStatus';
import {
  previewTargets,
  targetFailures,
  type TargetBatchPreview,
  type TargetCheckFailure,
} from './target-batch-preview';
import { WorkspaceHistoryInput } from './WorkspaceHistoryInput';
import { ArtifactBuildPicker } from './ArtifactBuildPicker';
import {
  branchLabel,
  graphKey,
  graphNodeLabels,
  isReleaseNode,
} from '../execution-graph-definition';
import type { GraphField, GraphFlow, GraphRun } from '../execution-graph-definition';
import { projectGraphPath, projectResourcePath } from '../../projects/project-workspace-route';
import { graphStartReadiness, type GraphWorkbenchScope } from '../graph-workbench-context';
import {
  simplifiedArtifactParameterKey,
  simplifiedConditionField,
  simplifiedEnvironmentEntries,
  simplifiedRuntimeInputs,
  simplifiedTarget,
  platformEntry,
  simplifiedWorkspaceArtifactField,
} from '../simplified-flow';

export { ExecutionGraphHistory } from './ExecutionGraphHistory';

type Inputs = {
  sceneId?: string;
  dependencyCache?: 'SKIP' | 'REBUILD';
  parameters: Record<string, unknown>;
  value?: string;
  serverIds?: string[];
};
type TargetBatchRun = { runId: string; serverId: string };
type ParameterEdits = Record<string, { schema: string; value: unknown }>;
export type GraphRunDrafts = Map<string, ParameterEdits> & { artifactStorageKey?: string };

function parameterSchema(field: GraphField) {
  return JSON.stringify([
    field.type,
    field.multiple,
    field.artifactType,
    field.source,
    field.options,
  ]);
}

function focusRunField(field: HTMLElement | undefined) {
  if (!field) return;
  const input = field.querySelector<HTMLElement>(
    'select:enabled, input:enabled:not([type="hidden"]), textarea:enabled, button:enabled',
  );
  field.scrollIntoView({ block: 'center' });
  (input ?? field).focus({ preventScroll: true });
}

function PlanIssueBanner({
  issue,
  flow,
  project,
}: {
  issue: ExecutionPlanIssue;
  flow: GraphFlow;
  project: ProjectDetail;
}) {
  const currentFlow = !issue.flowId || issue.flowId === flow.id;
  const node = currentFlow ? flow.nodes.find(({ id }) => id === issue.nodeId) : undefined;
  const field =
    runParameterFields(flow).find(({ id }) => id === issue.parameterId)?.name ??
    node?.inputs?.find(({ id }) => id === issue.fieldId)?.name;
  const location = [
    issue.flowName ?? (issue.flowId ? (currentFlow ? flow.name : issue.flowId) : undefined),
    issue.nodeName ?? node?.name ?? issue.nodeId,
    issue.fieldName ?? field ?? issue.fieldId,
  ]
    .filter(Boolean)
    .join(' / ');
  const repository =
    project.repositories.find(({ id }) => id === issue.repositoryId)?.name ?? issue.repositoryId;
  return (
    <div className="error-banner graph-plan-issue" role="alert">
      <AlertCircle size={17} aria-hidden="true" />
      <div>
        <strong>{planIssueLabels[issue.code]}</strong>
        {location && <p>{location}</p>}
        <p>{issue.message}</p>
        {issue.branchId && <p>分支 · {issue.branchId}</p>}
        {(repository || issue.commitSha) && (
          <p>
            {repository}
            {repository && issue.commitSha && ' · '}
            {issue.commitSha && <code>{issue.commitSha}</code>}
          </p>
        )}
      </div>
    </div>
  );
}

export function ExecutionGraphStart({
  project,
  path,
  version,
  flow,
  initialInputs,
  workbenchScope,
  drafts,
  focusFieldId,
  onRun,
}: {
  project: ProjectDetail;
  path: string;
  version: number;
  flow: GraphFlow;
  initialInputs?: Record<string, string>;
  workbenchScope: GraphWorkbenchScope;
  drafts?: GraphRunDrafts;
  focusFieldId?: string;
  onRun: (id: string) => void;
}) {
  const startNode = flow.nodes.find(({ type }) => type === 'START');
  const start = startNode?.start;
  const fixedSetIds = simplifiedEnvironmentEntries(start).flatMap((entry) =>
    entry.kind === 'SET' && entry.environmentSetId ? [entry.environmentSetId] : [],
  );
  const fixedSets = useProjectEnvironmentSets(project.id, Boolean(fixedSetIds.length));
  const fields = simplifiedRuntimeInputs(flow);
  const artifactInputs = start?.artifacts ?? [];
  const requiresUpstream = Boolean(
    artifactInputs.some(({ source }) => source === 'UPSTREAM') ||
    (start?.release?.useUpstreamArtifact && !start.release.allowArtifactOverride),
  );
  const artifactDefinitions = new Map(
    artifactInputs.map((artifact) => [
      simplifiedArtifactParameterKey(artifact),
      artifact.artifactDefinitionId,
    ]),
  );
  const workspaceField = fields.find(({ id }) => id === simplifiedWorkspaceArtifactField);
  const entryFields = fields.filter(({ id }) => id !== simplifiedWorkspaceArtifactField);
  const fixedTargets = simplifiedTarget(start);
  const catalog = useStepCatalog().data;
  const platform = platformEntry(flow.nodes, catalog);
  const environmentRole = start?.environmentRoleId;
  const sceneRequired = Boolean(
    environmentRole || flow.nodes.some((n) => n.resourceAction?.roleId || n.resourceQuery?.roleId),
  );
  const [sceneId, setScene] = useState('');
  const targets = useBatchTargetResources(!platform && !environmentRole);
  const hasCache = flow.nodes.some((n) => n.type === 'BUILD' && n.build?.dependencyCache);
  const [cacheMode, setCacheMode] = useState<Inputs['dependencyCache']>();
  const [runServerIds, setRunServerIds] = useState<string[]>([]);
  const targetIds = fixedTargets?.serverIds ?? runServerIds;
  const targetName = (id: string) =>
    targets.servers.data?.find((server) => server.id === id)?.name ?? id;
  const runtimePresets = Object.fromEntries(
    fields.flatMap(({ id }) =>
      initialInputs && Object.hasOwn(initialInputs, id) ? [[id, initialInputs[id]]] : [],
    ),
  );
  const hasRuntimePreset = ({ id }: GraphField) => Object.hasOwn(runtimePresets, id);
  const editableEntryFields = entryFields.filter((field) => !hasRuntimePreset(field));
  const shared = repeatedResourceTypes(editableEntryFields);
  const orderedEntryFields = [...editableEntryFields, ...entryFields.filter(hasRuntimePreset)];
  const draftKey = JSON.stringify([
    flow.id,
    flow.model,
    start?.release?.artifactDefinitionId,
    [...artifactDefinitions],
    workbenchScope.serviceId,
    workbenchScope.environmentId,
  ]);
  const artifactStorageKey =
    drafts?.artifactStorageKey && drafts.artifactStorageKey + ':' + version + ':' + draftKey;
  const [edits, setEdits] = useState<ParameterEdits>(() => {
    const memory = drafts?.get(draftKey);
    if (memory || !artifactStorageKey) return memory ?? {};
    try {
      return JSON.parse(sessionStorage.getItem(artifactStorageKey) ?? '{}') ?? {};
    } catch {
      return {};
    }
  });
  const parameters: Record<string, unknown> = {
    ...Object.fromEntries(
      fields.map((field) => {
        const edit = edits[field.id];
        return [
          field.id,
          edit?.schema === parameterSchema(field) ? edit.value : field.defaultValue,
        ];
      }),
    ),
    ...runtimePresets,
  };
  const [workspaceMode, setWorkspaceMode] = useState<'NEW' | 'HISTORICAL'>(() =>
    focusFieldId === simplifiedWorkspaceArtifactField ||
    parameters[simplifiedWorkspaceArtifactField]
      ? 'HISTORICAL'
      : 'NEW',
  );
  const historicalWorkspace = Boolean(
    workspaceField && (workspaceField.required || workspaceMode === 'HISTORICAL'),
  );
  const readiness = graphStartReadiness(flow, workbenchScope, project, parameters, {
    historicalWorkspace,
  });
  const fieldRefs = useRef(new Map<string, HTMLElement>());
  const scope: FieldScope = {
    serviceId: start?.release?.serviceId,
    artifactDefinitionId: start?.release?.artifactDefinitionId,
    targets: targetIds.length ? { serverIds: targetIds } : undefined,
    deliveryMethod: flow.nodes.find(isReleaseNode)?.deploy?.method,
  };
  const [singlePreview, setPreview] = useState<Preview>();
  const [batchPreview, setBatchPreview] = useState<TargetBatchPreview>();
  const [previewServer, setPreviewServer] = useState('');
  const [batchRuns, setBatchRuns] = useState<TargetBatchRun[]>();
  const preview =
    batchPreview?.targets.find(({ serverId }) => serverId === previewServer)?.preview ??
    singlePreview;
  const [revision, setRevision] = useState<{ previous: Preview; sections: string[] }>();
  const key = useRef('');
  const defaultsKey = useRef<{ version: number; value: string } | undefined>(undefined);
  const active = useRef<AbortController | null>(null);
  const [progress, setProgress] = useState<{ completed: number; total: number }>();
  const [verifiedTargets, setVerifiedTargets] = useState<string[]>([]);
  const [failures, setFailures] = useState<TargetCheckFailure[]>([]);
  const [batchNeedsPreview, setBatchNeedsPreview] = useState(false);
  function clearBatchFeedback() {
    setProgress(undefined);
    setFailures([]);
    setVerifiedTargets([]);
    setBatchNeedsPreview(false);
  }
  useEffect(() => () => active.current?.abort(), []);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  const [planIssue, setPlanIssue] = useState<ExecutionPlanIssue>();
  const issueParameter = planIssue && parameterForIssue(planIssue);
  const issueKind = planIssue && repairKind(planIssue.code);
  const runLocation = { ...workbenchScope, start: flow.id, version, field: focusFieldId };
  useEffect(() => {
    if (!focusFieldId) return;
    if (focusFieldId === simplifiedWorkspaceArtifactField) setWorkspaceMode('HISTORICAL');
    setPreview(undefined);
    setBatchPreview(undefined);
    setRevision(undefined);
    const frame = window.requestAnimationFrame(() =>
      focusRunField(fieldRefs.current.get(focusFieldId)),
    );
    return () => window.cancelAnimationFrame(frame);
  }, [focusFieldId]);
  const base = path + '/flows/' + encodeURIComponent(flow.id);
  const invalidParameter = start?.parameters?.some((p) =>
    needsParameter(p, parameters['input:' + p.key]),
  );
  const useDefaults =
    !sceneRequired &&
    !cacheMode &&
    (platform || fixedTargets?.serverIds.length === 1) &&
    !invalidParameter &&
    !historicalWorkspace &&
    !requiresUpstream &&
    !artifactInputs.some(({ source }) => source === 'RUN_PARAMETER') &&
    !start?.release?.useUpstreamArtifact &&
    start?.release?.artifactSource !== 'RUN_PARAMETER' &&
    !preview &&
    !revision &&
    !Object.keys(edits).length &&
    !Object.keys(initialInputs ?? {}).length;
  async function runDefaults() {
    if (active.current) return;
    const request = new AbortController();
    active.current = request;
    setBusy(true);
    setError('');
    setPlanIssue(undefined);
    if (defaultsKey.current?.version !== version)
      defaultsKey.current = { version, value: graphKey('defaults') };
    try {
      const result = await post<
        { outcome: 'STARTED'; runId: string } | { outcome: 'NEEDS_CONFIRMATION'; reason: string }
      >(
        base + '/run-defaults',
        { version, idempotencyKey: defaultsKey.current.value },
        request.signal,
      );
      if (request.signal.aborted) return;
      if (result.outcome === 'STARTED') {
        onRun(result.runId);
      } else {
        const checked = await post<Preview>(
          base + '/preview',
          {
            version,
            inputs: runtimeInputs(),
          },
          request.signal,
        );
        if (request.signal.aborted) return;
        key.current = graphKey('run');
        setPreview(checked);
      }
    } catch (err) {
      if (request.signal.aborted) return;
      if (err instanceof ApiError && err.planIssue) {
        showPlanIssue(err.planIssue);
      } else {
        setError(message(err));
      }
    } finally {
      if (!request.signal.aborted) {
        active.current = null;
        setBusy(false);
      }
    }
  }
  async function submit() {
    if (active.current) return;
    const request = new AbortController();
    active.current = request;
    setBusy(true);
    setError('');
    setPlanIssue(undefined);
    clearBatchFeedback();
    try {
      if (!preview) {
        const body = { version, inputs: runtimeInputs() };
        if (targetIds.length > 1) {
          setProgress({ completed: 0, total: targetIds.length });
          const checked = await previewTargets(base, body, request.signal, (update) => {
            if (request.signal.aborted) return;
            setProgress({ completed: update.completed, total: update.total });
            if (update.failure) {
              const failure = update.failure;
              setFailures((previous) => [...previous, failure]);
            }
          });
          if (request.signal.aborted) return;
          setProgress(undefined);
          setPreviewServer(checked.targets[0]!.serverId);
          setBatchPreview(checked);
        } else {
          const checked = await post<Preview>(base + '/preview', body, request.signal);
          if (request.signal.aborted) return;
          setPreview(checked);
        }
        key.current = graphKey('run');
      } else if (batchPreview) {
        const { runs, batchId } = await post<{ runs: TargetBatchRun[]; batchId?: string }>(
          base + '/run-targets',
          {
            version,
            inputs: runtimeInputs(),
            expectedConfigurationHash: batchPreview.configurationHash,
            expectedTargetHashes: Object.fromEntries(
              batchPreview.targets.map((target) => [
                target.serverId,
                target.preview.configurationHash,
              ]),
            ),
            idempotencyKey: key.current,
          },
          request.signal,
        );
        if (request.signal.aborted) return;
        clearDraft();
        if (batchId) window.location.hash = batchHref(project.id, batchId);
        else setBatchRuns(runs);
        setBatchPreview(undefined);
      } else {
        const run = await post<GraphRun>(
          base + '/run',
          {
            version,
            inputs: runtimeInputs(),
            expectedConfigurationHash: preview.configurationHash,
            expectedPlanSections: preview.planSections,
            idempotencyKey: key.current,
          },
          request.signal,
        );
        if (request.signal.aborted) return;
        clearDraft();
        onRun(run.id);
      }
    } catch (err) {
      if (request.signal.aborted) return;
      const apiError = err instanceof ApiError ? err : undefined;
      const issues = targetFailures(apiError);
      if (issues.length) {
        setFailures(issues);
        const partial = apiError?.details?.targets;
        if (Array.isArray(partial))
          setVerifiedTargets(
            partial.flatMap((entry) =>
              typeof entry?.serverId === 'string' ? [entry.serverId] : [],
            ),
          );
      }
      if (
        batchPreview &&
        apiError &&
        ([400, 403, 404, 409, 422].includes(apiError.status) || issues.length)
      ) {
        setBatchPreview(undefined);
        setBatchNeedsPreview(true);
      } else if (!preview && targetIds.length > 1) {
        setBatchNeedsPreview(true);
      }
      if (apiError?.planIssue) {
        showPlanIssue(apiError.planIssue);
      } else {
        const summary = message(err);
        setError(issues.some((issue) => issue.message === summary) ? '' : summary);
        if (preview && !batchPreview && apiError && [400, 409].includes(apiError.status)) {
          setRevision({ previous: preview, sections: apiError.changes });
          setPreview(undefined);
          setBatchPreview(undefined);
        }
      }
    } finally {
      if (!request.signal.aborted) {
        active.current = null;
        setBusy(false);
      }
    }
  }
  function runtimeInputs(): Inputs {
    const condition = parameters[simplifiedConditionField];
    return {
      value: typeof condition === 'string' && condition !== '' ? condition : undefined,
      sceneId: sceneRequired ? sceneId : undefined,
      serverIds: platform || environmentRole || fixedTargets ? undefined : runServerIds,
      dependencyCache: hasCache ? cacheMode : undefined,
      parameters: Object.fromEntries(
        fields.flatMap((field) => {
          const edit = edits[field.id];
          if (field.id === simplifiedConditionField) return [];
          if (field.id === simplifiedWorkspaceArtifactField && !historicalWorkspace) return [];
          if (!Object.hasOwn(runtimePresets, field.id) && edit?.schema !== parameterSchema(field))
            return [];
          const value = parameters[field.id];
          return value === undefined || (value === '' && field.type !== 'TEXT')
            ? []
            : [[field.id, value]];
        }),
      ),
    };
  }
  function clearDraft() {
    drafts?.delete(draftKey);
    if (artifactStorageKey) {
      try {
        sessionStorage.removeItem(artifactStorageKey);
      } catch {
        /* Browser storage may be disabled. */
      }
    }
  }
  function updateParameter(field: GraphField, value: unknown) {
    updateParameters({ [field.id]: value });
  }
  function updateParameters(changes: Record<string, unknown>) {
    const next = { ...(drafts?.get(draftKey) ?? edits) };
    for (const field of fields) {
      if (!Object.hasOwn(changes, field.id)) continue;
      const value = changes[field.id];
      if (value === undefined) delete next[field.id];
      else next[field.id] = { schema: parameterSchema(field), value };
    }
    drafts?.set(draftKey, next);
    if (artifactStorageKey) {
      const persisted = Object.fromEntries(
        Object.entries(next).filter(
          ([id, edit]) =>
            (artifactDefinitions.has(id) || id === simplifiedWorkspaceArtifactField) &&
            typeof edit.value === 'string',
        ),
      );
      try {
        if (Object.keys(persisted).length)
          sessionStorage.setItem(artifactStorageKey, JSON.stringify(persisted));
        else sessionStorage.removeItem(artifactStorageKey);
      } catch {
        /* In-memory edits are still available. */
      }
    }
    setEdits(next);
    clearBatchFeedback();
    setError('');
    if (planIssue) {
      setPlanIssue(undefined);
    }
  }
  function parameterForIssue(issue: ExecutionPlanIssue) {
    if (issue.flowId && issue.flowId !== flow.id) return;
    return issue.parameterId ?? (issue.nodeId === startNode?.id ? issue.fieldId : undefined);
  }
  function showPlanIssue(issue: ExecutionPlanIssue) {
    setPlanIssue(issue);
    setPreview(undefined);
    setBatchPreview(undefined);
    setRevision(undefined);
    const fieldId = parameterForIssue(issue);
    if (!fieldId || !fields.some(({ id }) => id === fieldId)) return;
    if (fieldId === simplifiedWorkspaceArtifactField) setWorkspaceMode('HISTORICAL');
    window.requestAnimationFrame(() => focusRunField(fieldRefs.current.get(fieldId)));
  }
  if (batchRuns)
    return (
      <section className="graph-fields">
        <h3>已为 {batchRuns.length} 台服务器创建运行记录</h3>
        <div className="heading-actions">
          {batchRuns.map(({ runId, serverId }) => (
            <button
              key={runId}
              type="button"
              className="button secondary"
              onClick={() => onRun(runId)}
            >
              查看 {targetName(serverId)}
            </button>
          ))}
          <button
            type="button"
            className="button secondary"
            onClick={() => setBatchRuns(undefined)}
          >
            返回运行参数
          </button>
        </div>
      </section>
    );
  return (
    <form
      className="graph-run-form"
      onSubmit={(e) => {
        e.preventDefault();
        void submit();
      }}
    >
      <h3>{preview ? '确认执行预览' : revision ? '预览已失效' : '运行参数'}</h3>
      {start?.release?.serviceId && (
        <GraphServiceLogHint
          project={project}
          serviceId={start.release.serviceId}
          servers={targets.servers}
        />
      )}
      <fieldset
        aria-label="运行输入"
        disabled={busy || Boolean(preview || revision)}
        hidden={Boolean(preview || revision)}
      >
        {hasCache && (
          <Field label="本次依赖缓存">
            <select
              value={cacheMode ?? ''}
              onChange={(e) => {
                setCacheMode((e.target.value || undefined) as Inputs['dependencyCache']);
                clearBatchFeedback();
              }}
            >
              <option value="">按节点设置恢复</option>
              <option value="SKIP">仅本次跳过，不读写缓存</option>
              <option value="REBUILD">仅本次重建，正常安装后更新</option>
            </select>
          </Field>
        )}
        {sceneRequired && (
          <Field
            label="场景实例"
            hint={
              environmentRole
                ? '执行服务器来自实例的发布环境，提交时复核审批与权限。'
                : '预览后将固定本次实例与角色绑定修订。'
            }
          >
            <select
              required
              value={sceneId}
              onChange={(e) => {
                setScene(e.target.value);
                clearBatchFeedback();
              }}
            >
              <option value="">请选择获准的实例</option>
              {catalog?.scenes?.map((s) => (
                <option key={s.id} value={s.id}>
                  {s.name} · {s.id} · 修订 {s.revision}
                </option>
              ))}
            </select>
          </Field>
        )}
        {platform && !preview && (
          <p className="field-note">平台运行 · 此入口无需执行服务器或工作区。</p>
        )}
        {!platform && !environmentRole && !fixedTargets && (
          <div className="graph-run-target-picker">
            <strong>执行服务器</strong>
            <BatchTargetPicker
              resources={targets}
              selection={{ serverIds: runServerIds }}
              fixedServers
              maxServers={100}
              onChange={({ serverIds }) => {
                setRunServerIds(serverIds ?? []);
                clearBatchFeedback();
                setPlanIssue(undefined);
                setError('');
              }}
            />
            {targetIds.length > 1 && <p className="field-note">每台服务器各运行一次完整执行流。</p>}
          </div>
        )}
        {workspaceField && (
          <div className="workspace-history-setup">
            {!workspaceField.required && (
              <Field label="工作区来源">
                <select
                  value={workspaceMode}
                  onChange={(event) => {
                    const mode = event.target.value === 'NEW' ? 'NEW' : 'HISTORICAL';
                    setWorkspaceMode(mode);
                    clearBatchFeedback();
                    setError('');
                    if (mode === 'NEW') updateParameter(workspaceField, undefined);
                  }}
                >
                  <option value="NEW">
                    {flow.nodes.some((n) => n.type === 'CHECKOUT') ? '按源码检出' : '使用新工作区'}
                  </option>
                  <option value="HISTORICAL">从历史工作区重建</option>
                </select>
              </Field>
            )}
            {historicalWorkspace && (
              <div
                className="graph-run-field workspace-history-picker"
                tabIndex={-1}
                ref={(element) => {
                  if (element) fieldRefs.current.set(workspaceField.id, element);
                  else fieldRefs.current.delete(workspaceField.id);
                }}
              >
                <WorkspaceHistoryInput
                  projectId={project.id}
                  projectName={project.name}
                  serverIds={targetIds}
                  value={parameters[workspaceField.id]}
                  change={(id) => updateParameter(workspaceField, id)}
                />
                <p className="field-note">校验整工作区归档后，在本次新目录中恢复并跳过源码检出。</p>
              </div>
            )}
          </div>
        )}
        {editableEntryFields.some((field) => artifactDefinitions.has(field.id)) && (
          <ArtifactBuildPicker
            key={draftKey}
            projectId={project.id}
            serviceId={start?.release?.serviceId}
            bindings={editableEntryFields.flatMap((field) => {
              const definitionId = artifactDefinitions.get(field.id);
              return definitionId ? [{ fieldId: field.id, definitionId }] : [];
            })}
            values={parameters}
            fill={updateParameters}
          />
        )}
        {orderedEntryFields.map((field) => {
          const parameter = start?.parameters?.find((p) => 'input:' + p.key === field.id);
          const artifactDefinitionId = artifactDefinitions.get(field.id);
          return (
            <div
              key={field.id}
              className="graph-run-field"
              tabIndex={-1}
              ref={(element) => {
                if (element) fieldRefs.current.set(field.id, element);
                else fieldRefs.current.delete(field.id);
              }}
            >
              {artifactDefinitionId && <strong>{field.name}</strong>}
              {parameter ? (
                <ParameterControl
                  param={parameter}
                  value={parameters[field.id]}
                  disabled={hasRuntimePreset(field)}
                  change={(v) => updateParameter(field, v)}
                />
              ) : (
                <GraphFieldValue
                  field={field}
                  project={project}
                  scope={
                    artifactDefinitionId
                      ? { artifactDefinitionId, serviceId: scope.serviceId, targets: scope.targets }
                      : scope
                  }
                  disabled={hasRuntimePreset(field)}
                  checkRequired
                  canManageProjectResources={!shared.has(field.type)}
                  artifactInstancesOnly
                  value={parameters[field.id]}
                  change={(value) => updateParameter(field, value)}
                />
              )}
            </div>
          );
        })}
        {shared.size > 0 && (
          <div className="workbench-actions">
            <GraphFieldCreateActions project={project} types={shared} canManageProjectResources />
          </div>
        )}
        {fixedTargets && (
          <p className="field-note">
            执行服务器 · {targetIds.map(targetName).join('、')}
            {targetIds.length > 1 && '。每台服务器各运行一次完整执行流。'}
          </p>
        )}
        {fixedSetIds.length > 0 && (
          <p className="field-note">
            变量集合
            {fixedSetIds.map((id, index) => (
              <span key={id + ':' + index}>
                {' · '}
                <a
                  className="text-link"
                  href={
                    '#' +
                    projectResourcePath(project.id, {
                      resource: 'environment-sets',
                      environmentSetId: id,
                      origin: workbenchScope.origin,
                      originQuery: workbenchScope.originQuery,
                    })
                  }
                >
                  {fixedSets.data?.find((set) => set.id === id)?.name ??
                    (fixedSets.loading ? '正在读取集合' : '集合不可用')}
                </a>
              </span>
            ))}
          </p>
        )}
      </fieldset>
      {!preview && !revision && (
        <ExecutionGraphStartStatus
          readiness={readiness}
          flow={flow}
          project={project}
          repairStart={runLocation}
          parametersOnPage
        />
      )}
      {Object.keys(runtimePresets).length > 0 && (
        <p className="field-note">已填入当前入口传来的参数。</p>
      )}
      {requiresUpstream && (
        <p className="field-note">此流使用上游产物，通过配置的上游触发器运行。</p>
      )}
      {revision && (
        <ExecutionPlanChanges
          previous={revision.previous}
          current={preview}
          sections={revision.sections}
          project={project}
        />
      )}
      {preview && (
        <div className="graph-review" aria-label="执行预览">
          <strong>
            {flow.name} · v{preview.version}
          </strong>
          {batchPreview && (
            <Field label={`已核验 ${batchPreview.targets.length} 台服务器 · 查看执行计划`}>
              <select
                value={previewServer}
                onChange={(event) => setPreviewServer(event.target.value)}
              >
                {batchPreview.targets.map(({ serverId }) => (
                  <option key={serverId} value={serverId}>
                    {targetName(serverId)}
                  </option>
                ))}
              </select>
            </Field>
          )}
          <ul className="graph-edge-list">
            {preview.nodes.map((node) => (
              <li key={node.nodeId}>
                {node.name}
                {node.selected !== false &&
                  (node.type === 'APPROVAL' || node.type === 'SOURCE_REVIEW') && (
                    <small> · {graphNodeLabels[node.type]}</small>
                  )}
                {node.selected === false && <small> · 跳过</small>}
                {node.conditional && <small> · 视分支结果执行</small>}
              </li>
            ))}
          </ul>
          {Boolean(preview.routing?.length) && (
            <details className="graph-field-card">
              <summary>执行路线</summary>
              <ul className="graph-edge-list">
                {preview.routing?.map(({ from, to, when, status }) => {
                  const source = flow.nodes.find(({ id }) => id === from);
                  const target = flow.nodes.find(({ id }) => id === to);
                  const labels = {
                    CERTAIN: '纳入',
                    POSSIBLE: '待分支决定',
                    EXCLUDED: '本次跳过',
                    OUTSIDE_FLOW: '流外',
                  };
                  return (
                    <li key={JSON.stringify([from, to, when])}>
                      {source?.name ?? from} → {target?.name ?? to}
                      {when && <small> · {branchLabel(when, source)}</small>}
                      <small> · {labels[status]}</small>
                    </li>
                  );
                })}
              </ul>
            </details>
          )}
          <GraphRunResults
            values={Object.fromEntries(
              fields
                .filter(
                  ({ type, id }) =>
                    !['VARIABLES', 'CREDENTIAL'].includes(type) &&
                    id !== simplifiedWorkspaceArtifactField &&
                    preview.parameters?.[id] !== undefined,
                )
                .map(({ id }) => [id, preview.parameters?.[id]]),
            )}
            labels={Object.fromEntries(fields.map(({ id, name }) => [id, name]))}
            title="已固定的运行输入"
          />
          <ExecutionPlan
            preview={preview}
            project={project}
            origin={workbenchScope.origin}
            originQuery={workbenchScope.originQuery}
            returnPath={projectGraphPath(project.id, {
              ...workbenchScope,
              start: flow.id,
              pane: 'run',
            })}
          />
        </div>
      )}
      {progress && (
        <p className="field-note" role="status">
          已核验 {progress.completed} / {progress.total} 台服务器
        </p>
      )}
      {verifiedTargets.length > 0 && (
        <p className="field-note">已通过核验：{verifiedTargets.map(targetName).join('、')}</p>
      )}
      {failures.length > 0 && (
        <div className="graph-fields" aria-label="核验失败的服务器">
          <strong>{failures.length} 台服务器核验失败</strong>
          <ul className="graph-edge-list">
            {failures.map((failure) => (
              <li key={failure.serverId}>
                <strong>{targetName(failure.serverId)}</strong> · {failure.message}
              </li>
            ))}
          </ul>
        </div>
      )}
      {planIssue ? (
        <PlanIssueBanner issue={planIssue} flow={flow} project={project} />
      ) : (
        <ErrorBanner error={error} />
      )}
      {planIssue && issueKind && (
        <ExecutionGraphRepairLinks
          project={project}
          flow={flow}
          start={runLocation}
          issue={{
            ...planIssue,
            kind: issueKind,
            parameterId: issueParameter,
            serviceId: planIssue.serviceId ?? scope.serviceId,
            environmentId: planIssue.environmentId ?? scope.environmentId,
          }}
          parametersOnPage
        />
      )}
      <div className="heading-actions">
        {(preview || revision) && (
          <button
            type="button"
            className="button secondary"
            disabled={busy}
            onClick={() => {
              setPreview(undefined);
              setBatchPreview(undefined);
              setRevision(undefined);
              clearBatchFeedback();
              setError('');
              setPlanIssue(undefined);
            }}
          >
            返回修改参数
          </button>
        )}
        {useDefaults && (
          <button
            type="button"
            className="button primary"
            disabled={busy}
            onClick={() => void runDefaults()}
          >
            <Play size={15} /> 按默认配置立即运行
          </button>
        )}
        <button
          type="submit"
          className={`button ${useDefaults ? 'secondary' : 'primary'}`}
          disabled={
            busy ||
            invalidParameter ||
            (sceneRequired && !sceneId) ||
            (!platform && !environmentRole && !targetIds.length) ||
            (!preview && historicalWorkspace && !parameters[simplifiedWorkspaceArtifactField]) ||
            requiresUpstream
          }
        >
          <Play size={15} />
          {busy
            ? batchPreview
              ? '正在重新核验并提交…'
              : progress
                ? '正在核验…'
                : '处理中…'
            : batchPreview
              ? `确认启动 ${batchPreview.targets.length} 台服务器`
              : preview
                ? '确认启动'
                : revision || batchNeedsPreview
                  ? '重新预览'
                  : '预览运行'}
        </button>
      </div>
    </form>
  );
}
