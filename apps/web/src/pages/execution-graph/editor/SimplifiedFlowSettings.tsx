import { SourceOptions } from './SourceOptions';
import { DependencyCacheSettings } from './DependencyCacheSettings';
import { ReportSettings } from './ReportSettings';
import { RetryPolicy } from './RetryPolicy';
import { EntryParameterEditor } from '../EntryParameters';
import { Plus } from 'lucide-react';
import { useContext, useId, useState } from 'react';
import { EditableCombobox } from '../../../EditableCombobox';
import { useResource } from '../../../api';
import { DeleteIconButton, Field } from '../../../components';
import type { ProjectDetail, ProjectExecutionSettings } from '../../../models';
import { BatchTargetPicker, useBatchTargetResources } from '../../operations/CompactTargetPicker';
import { EntrySourceSettings } from '../EntrySources';
import { effectiveNodeType, graphKey } from '../execution-graph-definition';
import type { GraphField, GraphNode } from '../execution-graph-definition';
import {
  isSimplifiedAction,
  producesWorkspace,
  platformEntry,
  simplifiedEnvironmentEntries,
  simplifiedEnvironmentPatch,
  simplifiedNodeGroups,
  simplifiedNodeLabel,
  simplifiedSourceDirectory,
  simplifiedTarget,
  simplifiedWorkspaceRetention,
  workspaceRetentionLabels,
  type SimplifiedAction,
  type SimplifiedFinish,
  type SimplifiedGitRef,
  type SimplifiedSource,
  type SimplifiedStart,
  type SimplifiedWorkspaceRetention,
} from '../simplified-flow';
import { GraphFieldValue, referenceId } from './ExecutionGraphFields';
import { GraphResourceDialog } from '../GraphResourceDialog';
import { GraphServiceLogHint } from '../GraphServiceLogHint';
import { useStepCatalog } from '../StepProvider';
import { GraphResourceContext } from '../graph-resource-context';
import { SimplifiedEnvironmentSettings } from './SimplifiedEnvironmentSettings';
import { SimplifiedArtifactInputs, SimplifiedArtifactOutputs } from './SimplifiedArtifactSettings';

type NodeSettings = {
  node: GraphNode;
  project: ProjectDetail;
  canEdit: boolean;
  patch: (fields: Partial<GraphNode>) => void;
};

export function SimplifiedText({
  id,
  label,
  value,
  placeholder,
  canEdit,
  change,
  multiline,
  hint,
}: {
  id: string;
  label: string;
  value?: string;
  placeholder?: string;
  canEdit: boolean;
  change: (value: string | undefined) => void;
  multiline?: boolean;
  hint?: string;
}) {
  if (!canEdit && multiline && value) {
    return (
      <div className="field graph-readonly-command" data-graph-node-field={id}>
        <span>{label}</span>
        <pre>{value}</pre>
      </div>
    );
  }
  return (
    <Field label={label} hint={canEdit ? hint : undefined}>
      {canEdit && multiline ? (
        <textarea
          data-graph-node-field={id}
          rows={4}
          value={value ?? ''}
          placeholder={placeholder}
          onChange={(event) => change(event.target.value || undefined)}
        />
      ) : (
        <input
          data-graph-node-field={id}
          value={value ?? ''}
          placeholder={canEdit ? placeholder : '未设置'}
          readOnly={!canEdit}
          onChange={(event) => change(event.target.value || undefined)}
        />
      )}
    </Field>
  );
}

function Check({
  label,
  value,
  canEdit,
  change,
  id,
}: {
  label: string;
  value?: boolean;
  canEdit: boolean;
  change: (checked: boolean) => void;
  id?: string;
}) {
  return (
    <label className="checkbox-row">
      <input
        data-graph-node-field={id}
        type="checkbox"
        checked={value ?? false}
        disabled={!canEdit}
        onChange={(event) => change(event.target.checked)}
      />
      {label}
    </label>
  );
}

export function SimplifiedStartSettings({
  node,
  project,
  canEdit,
  flowNodes,
  patch,
}: NodeSettings & { flowNodes: GraphNode[] }) {
  const start = node.start ?? {};
  const executionModeId = useId();
  const resourceContext = useContext(GraphResourceContext);
  const [picker, setPicker] = useState<{ nodeId: string; line: string | null } | null>(null);
  const canCreateRepository =
    canEdit &&
    project.id &&
    !project.archived &&
    resourceContext &&
    resourceContext.role !== 'VIEWER';
  const patchStart = (next: Partial<SimplifiedStart>) => patch({ start: { ...start, ...next } });
  const sources = start.sources ?? [];
  const fixedExecution =
    start.execution?.serverIds !== undefined || Boolean(start.execution?.serverId);
  const legacyExecution = !canEdit
    ? (start.execution as { location?: string; groupId?: string } | undefined)
    : undefined;
  const serviceId = start.release?.serviceId;
  const legacyRelease = Object.keys(start.release ?? {}).some((field) => field !== 'serviceId');
  type Scheduling = NonNullable<SimplifiedStart['scheduling']>;
  const scheduling: Scheduling = start.scheduling ?? { mode: 'PARALLEL' };
  const updateScheduling = (next: Partial<Scheduling>) =>
    patchStart({ scheduling: { ...scheduling, ...next } });
  const modes = {
    PARALLEL: '并行运行',
    FIFO: '按提交顺序串行',
    LATEST: '保留运行中任务，仅保留最新排队任务',
    CANCEL_SAFE: '取消可安全中止的构建，保留最新任务',
  };
  const deployment = start.deployment ?? {};
  const updateDeployment = (change: Partial<NonNullable<SimplifiedStart['deployment']>>) => {
    const next = { ...deployment, ...change };
    patchStart({ deployment: Object.values(next).some(Boolean) ? next : undefined });
  };
  const commands = flowNodes.filter((item) => effectiveNodeType(item) === 'SHELL');
  const producesFiles = flowNodes.some(producesWorkspace);
  const stepCatalog = useStepCatalog();
  const environmentRoles =
    stepCatalog.data?.sceneRoles?.filter((r) => r.kind === 'ENVIRONMENT') ?? [];
  const platform = resourceContext && platformEntry([node, ...flowNodes], stepCatalog.data);
  const hasCheckout = flowNodes.some((item) => effectiveNodeType(item) === 'CHECKOUT');
  const targets = useBatchTargetResources(fixedExecution);
  const runtime = useResource<ProjectExecutionSettings>(
    producesFiles && project.id ? '/projects/' + project.id + '/execution-settings' : null,
  );
  const environmentEntries = simplifiedEnvironmentEntries(start);

  function updateSources(next: SimplifiedSource[]) {
    const missingSource = (id: string) => !next.some((source) => source.id === id);
    patchStart({
      sources: next,
      ...(environmentEntries.some(
        (entry) => entry.kind === 'FILE' && missingSource(entry.sourceId),
      ) &&
        simplifiedEnvironmentPatch(
          environmentEntries.map((entry) =>
            entry.kind === 'FILE' && missingSource(entry.sourceId)
              ? { ...entry, sourceId: '' }
              : entry,
          ),
        )),
    });
  }
  function sourceChange(id: string, config: Partial<SimplifiedSource>) {
    updateSources(sources.map((source) => (source.id === id ? { ...source, ...config } : source)));
  }
  function selectSourceRepository(lineId: string, repositoryId?: string) {
    const source = sources.find((row) => row.id === lineId);
    if (source && source.repositoryId !== repositoryId)
      sourceChange(lineId, { repositoryId, ref: undefined, submodules: undefined, lfs: undefined });
  }
  function control(
    id: string,
    name: string,
    kind: GraphField['type'],
    value: unknown,
    change: (value: unknown) => void,
    options?: Partial<GraphField>,
  ) {
    return (
      <div className="graph-fields" data-graph-node-field={id}>
        <GraphFieldValue
          project={project}
          field={{ id, name, type: kind, required: false, ...options }}
          value={value}
          change={(next) => change(kind === 'SERVICE' ? referenceId(next) || undefined : next)}
          disabled={!canEdit}
          canManageProjectResources={canEdit && kind !== 'REPOSITORY'}
          compactTargets
        />
      </div>
    );
  }
  const selectedTargets = simplifiedTarget(start);
  const projectWorkspace =
    (runtime.data?.effective.targetWorkspaceRoot ?? '~/.veyops/workspace').replace(/\/+$/, '') +
    '/' +
    project.slug;
  return (
    <div className="graph-start-config">
      {(environmentRoles.length > 0 || start.environmentRoleId) && (
        <Field label="发布环境角色">
          <select
            disabled={!canEdit}
            value={start.environmentRoleId ?? ''}
            onChange={(e) =>
              patchStart({ environmentRoleId: e.target.value || undefined, execution: undefined })
            }
          >
            <option value="">不绑定环境角色</option>
            {environmentRoles.map((r) => (
              <option key={r.id} value={r.id}>
                {r.name}
              </option>
            ))}
          </select>
        </Field>
      )}
      {start.environmentRoleId ? (
        <p className="field-note">服务器由运行时选择的场景实例确定。</p>
      ) : platform ? (
        <p className="field-note" data-graph-node-field="start.execution">
          平台运行 · 加入命令、构建或需要目标系统信息的步骤后，可配置执行服务器。
        </p>
      ) : (
        <div
          className="graph-fields graph-execution-settings"
          data-graph-node-field="start.execution"
        >
          <div className="graph-execution-row">
            <label className="field graph-execution-label" htmlFor={executionModeId}>
              执行服务器
            </label>
            <select
              id={executionModeId}
              data-graph-node-field="start.execution.serverId"
              value={fixedExecution ? 'FIXED' : 'RUNTIME'}
              disabled={!canEdit}
              onChange={(event) =>
                patchStart({
                  execution: event.target.value === 'FIXED' ? { serverIds: [] } : undefined,
                })
              }
            >
              <option value="RUNTIME">运行时选择</option>
              <option value="FIXED">固定服务器</option>
            </select>
            {fixedExecution && (
              <div
                className="graph-execution-targets"
                data-graph-node-field="start.execution.serverIds"
              >
                <BatchTargetPicker
                  resources={targets}
                  selection={selectedTargets ?? {}}
                  fixedServers
                  maxServers={100}
                  disabled={!canEdit}
                  onChange={(selection) =>
                    patchStart({
                      execution: {
                        serverIds: selection.serverIds ?? [],
                      },
                    })
                  }
                />
              </div>
            )}
          </div>
          <p className="field-note graph-workspace-path">
            每台服务器各自运行一次完整执行流。
            {producesFiles && project.id && legacyExecution?.location !== 'MANAGER' && (
              <>
                {' '}
                工作区 · <code>{projectWorkspace}/&lt;执行 ID&gt;</code>
              </>
            )}
          </p>
        </div>
      )}
      <EntryParameterEditor
        parameters={start.parameters}
        canEdit={canEdit}
        variables={[
          ...new Set(
            environmentEntries.flatMap((e) =>
              e.kind === 'VARIABLE' && !e.credentialId && e.value !== undefined ? [e.key] : [],
            ),
          ),
        ]}
        change={(parameters) => patchStart({ parameters })}
      />
      {project.id && (
        <EntrySourceSettings
          start={start}
          canEdit={canEdit}
          change={(allowedSources) => patchStart({ allowedSources })}
        />
      )}
      <details className="graph-field-card" data-graph-node-field="start.scheduling">
        <summary>入口调度 · {modes[scheduling.mode]}</summary>
        <Field
          label="并发策略"
          hint={
            platform
              ? '排队和超时按当前入口计算。'
              : '仍受服务器并发上限、发布审批和同一部署目标写入保护约束。'
          }
        >
          <select
            value={scheduling.mode}
            disabled={!canEdit}
            onChange={(e) => updateScheduling({ mode: e.target.value as Scheduling['mode'] })}
          >
            {Object.entries(modes).map(([key, label]) => (
              <option value={key} key={key}>
                {label}
              </option>
            ))}
          </select>
        </Field>
        <Field
          label="整链时限（秒）"
          hint="留空不限制。排队结束后计时，等待、并行分支和重试共用时限。最长 7 天。"
        >
          <input
            data-graph-node-field="start.scheduling.timeoutSeconds"
            type="number"
            min={1}
            max={604800}
            value={scheduling.timeoutSeconds ?? ''}
            readOnly={!canEdit}
            onChange={(e) =>
              updateScheduling({
                timeoutSeconds: e.target.value ? Number(e.target.value) : undefined,
              })
            }
          />
        </Field>
        {scheduling.mode === 'CANCEL_SAFE' && (
          <p className="field-note">
            仅适用于可中断的构建。开始执行自定义命令、审批或发布后，后续运行会等待原任务结束。
          </p>
        )}
        {scheduling.mode !== 'PARALLEL' && (
          <Field label="独立队列范围">
            <select
              disabled={!canEdit}
              value={scheduling.scope ?? 'FLOW'}
              onChange={(e) => updateScheduling({ scope: e.target.value as Scheduling['scope'] })}
            >
              <option value="FLOW">整个入口</option>
              <option value="REF">按仓库和分支</option>
              {!platform && <option value="TARGET">按目标服务器</option>}
              {!platform && <option value="REF_TARGET">按仓库、分支和目标服务器</option>}
            </select>
          </Field>
        )}
        {hasCheckout && (
          <Field
            label="推送构建"
            hint="逐次模式仅接受签名推送，验证授权分支最近 128 个提交。晚到的旧提交可构建，不能自动覆盖新部署。"
          >
            <select
              disabled={!canEdit}
              value={scheduling.pushes ?? 'HEAD'}
              onChange={(e) => updateScheduling({ pushes: e.target.value as Scheduling['pushes'] })}
            >
              <option value="HEAD">仅构建当前分支最新提交</option>
              <option value="EACH">逐次构建可验证的推送提交</option>
            </select>
          </Field>
        )}
      </details>
      {(hasCheckout || sources.length > 0) && (
        <fieldset
          className="graph-fields graph-source-settings"
          data-graph-node-field="start.sources"
        >
          <legend>源码</legend>
          {hasCheckout && !sources.length && (
            <p className="field-note">添加要拉取的项目仓库和版本。</p>
          )}
          {sources.map((source, index) => {
            const sourcePath = 'start.sources.' + source.id + '.';
            const repo = project.repositories.find(({ id }) => source.repositoryId === id);
            const legacy = !canEdit
              ? (source as SimplifiedSource & {
                  parentDirectory?: string;
                  allowRefOverride?: boolean;
                })
              : undefined;
            const directory = repo && simplifiedSourceDirectory(repo.cloneUrl);
            return (
              <div
                className="graph-field-card graph-entry-card form-card-with-actions"
                key={source.id}
              >
                <div className="graph-entry-body">
                  <div className="graph-source-fields">
                    {control(
                      sourcePath + 'repositoryId',
                      '项目仓库',
                      'REPOSITORY',
                      source.repositoryId,
                      (value) => selectSourceRepository(source.id, value as string | undefined),
                    )}
                    {canCreateRepository && (
                      <button
                        type="button"
                        className="button secondary small"
                        onClick={() => setPicker({ nodeId: node.id, line: source.id })}
                      >
                        从其他仓库添加
                      </button>
                    )}
                    <div data-graph-node-field={sourcePath + 'ref'}>
                      <GraphFieldValue
                        project={project}
                        field={{
                          id: source.id,
                          name: 'Git 版本',
                          type: 'GIT_REF',
                          required: false,
                        }}
                        value={source.ref}
                        change={(value) =>
                          sourceChange(source.id, { ref: value as SimplifiedGitRef | undefined })
                        }
                        disabled={!canEdit}
                        scope={{ repositoryId: source.repositoryId }}
                        useRepositoryDefault
                      />
                    </div>
                  </div>
                  <SourceOptions
                    source={source}
                    canEdit={canEdit}
                    repositories={project.repositories}
                    onChange={(patch) => sourceChange(source.id, patch)}
                  />
                  {(directory || legacy?.allowRefOverride) && (
                    <div className="graph-source-footer">
                      {directory && (
                        <span className="field-note graph-workspace-path">
                          源码目录 ·{' '}
                          <code>
                            ./
                            {legacy?.parentDirectory && legacy.parentDirectory !== '.'
                              ? `${legacy.parentDirectory}/`
                              : ''}
                            {directory}
                          </code>
                        </span>
                      )}
                      {legacy?.allowRefOverride && (
                        <span className="field-note">此发布版本允许运行时更换 Git 版本。</span>
                      )}
                    </div>
                  )}
                </div>
                {canEdit && (
                  <div className="form-card-actions">
                    <DeleteIconButton
                      label={'移除源码 ' + (repo?.name ?? index + 1)}
                      onClick={() => updateSources(sources.filter(({ id }) => id !== source.id))}
                    />
                  </div>
                )}
              </div>
            );
          })}
          {canEdit && (
            <div className="workbench-actions">
              {hasCheckout && sources.length < 12 && (
                <button
                  type="button"
                  className="button secondary small add-action"
                  onClick={() => updateSources([...sources, { id: graphKey('source') }])}
                >
                  <Plus size={14} aria-hidden="true" /> 添加源码
                </button>
              )}
              {canCreateRepository && sources.length < 12 && (
                <button
                  type="button"
                  className="button secondary small add-action"
                  onClick={() => setPicker({ nodeId: node.id, line: null })}
                >
                  <Plus size={14} aria-hidden="true" /> 从其他仓库添加并新增源码
                </button>
              )}
            </div>
          )}
          {canCreateRepository && picker?.nodeId === node.id && (
            <GraphResourceDialog
              kind="repository"
              selectForFlow
              project={project}
              role={resourceContext.role}
              onClose={() => setPicker(null)}
              onSaved={(repository) => {
                if (picker.line) selectSourceRepository(picker.line, repository.id);
                else if (sources.length < 12)
                  updateSources([
                    ...sources,
                    { id: graphKey('source'), repositoryId: repository.id },
                  ]);
                setPicker(null);
                void resourceContext.reload();
              }}
            />
          )}
        </fieldset>
      )}
      {!platform &&
        project.id &&
        (project.services.length > 0 || serviceId) &&
        control('start.release.serviceId', '关联项目服务（可选）', 'SERVICE', serviceId, (value) =>
          patchStart({ release: value ? { serviceId: String(value) } : undefined }),
        )}
      {serviceId && (
        <GraphServiceLogHint
          project={project}
          serviceId={serviceId}
          servers={fixedExecution ? targets.servers : undefined}
        />
      )}
      {!!commands.length && (
        <details className="graph-field-card">
          <summary>
            部署写入保护 · {deployment.scope || (serviceId ? '按服务和目标' : '未声明')}
          </summary>
          <p className="field-note">
            会改动线上服务的脚本，请关联服务或声明共享范围。写入同一位置的所有入口请使用相同的设置。
          </p>
          <Field label="共享范围（可选）" hint="同项目、同服务器按此名称互斥。留空按关联服务保护。">
            <input
              disabled={!canEdit}
              value={deployment.scope ?? ''}
              maxLength={64}
              pattern="[a-zA-Z0-9_-]{1,64}"
              placeholder="如 api-prod"
              onChange={(e) => updateDeployment({ scope: e.target.value || undefined })}
            />
          </Field>
          {(deployment.scope || serviceId) && (
            <>
              <Field label="部署命令" hint="仅有一个写入步骤时可单独指定，其他步骤可并行构建。">
                <select
                  disabled={!canEdit}
                  value={deployment.writeNodeId ?? ''}
                  onChange={(e) =>
                    updateDeployment({
                      writeNodeId: e.target.value || undefined,
                      verificationNodeId: undefined,
                    })
                  }
                >
                  <option value="">从首个命令开始保护所有命令</option>
                  {commands.map((item) => (
                    <option key={item.id} value={item.id}>
                      {item.name}
                    </option>
                  ))}
                </select>
              </Field>
              <Field
                label="业务验证节点（可选）"
                hint="先指定部署命令，再选择其下游的检查或命令。失败将阻止成功分发，不会自动回滚。"
              >
                <select
                  disabled={!canEdit || !deployment.writeNodeId}
                  value={deployment.verificationNodeId ?? ''}
                  onChange={(e) =>
                    updateDeployment({ verificationNodeId: e.target.value || undefined })
                  }
                >
                  <option value="">不声明业务验证</option>
                  {flowNodes
                    .filter(
                      (n) =>
                        n.id !== deployment.writeNodeId &&
                        ['CHECK', 'SHELL'].includes(effectiveNodeType(n)),
                    )
                    .map((n) => (
                      <option key={n.id} value={n.id}>
                        {n.name}
                      </option>
                    ))}
                </select>
              </Field>
              <Check
                label="允许不同分支按来源运行的提交顺序发布"
                value={deployment.sourcePolicy === 'SUBMISSION'}
                canEdit={canEdit}
                change={(checked) =>
                  updateDeployment({ sourcePolicy: checked ? 'SUBMISSION' : undefined })
                }
              />
            </>
          )}
        </details>
      )}
      {legacyRelease && (
        <div className="graph-field-card graph-entry-card" data-graph-node-field="start.release">
          <p className="field-note">此节点包含旧的发布配置。请在引用产物中设置各个产物来源。</p>
          {canEdit && (
            <div>
              <button
                type="button"
                className="text-button danger-text"
                onClick={() =>
                  patchStart({
                    release: serviceId ? { serviceId } : undefined,
                    artifacts: start.artifacts ?? [],
                  })
                }
              >
                清除旧发布配置
              </button>
            </div>
          )}
        </div>
      )}
      {!platform && project.id && (
        <SimplifiedArtifactInputs
          consumers={flowNodes.filter((n) =>
            ['SHELL', 'BUILD', 'CHECK'].includes(effectiveNodeType(n)),
          )}
          entries={start.artifacts ?? []}
          project={project}
          serviceId={serviceId}
          canEdit={canEdit}
          change={(artifacts) => patchStart({ artifacts })}
        />
      )}
      <SimplifiedEnvironmentSettings
        entries={environmentEntries}
        sources={sources}
        project={project}
        canEdit={canEdit}
        change={(next) => patchStart(simplifiedEnvironmentPatch(next))}
      />
    </div>
  );
}

export function SimplifiedEndSettings({
  node,
  project,
  canEdit,
  patch,
  flowNodes,
}: NodeSettings & { flowNodes: GraphNode[] }) {
  const finish = node.finish ?? {};
  const stepCatalog = useStepCatalog();
  const projectContext = useContext(GraphResourceContext);
  if (projectContext && platformEntry([node, ...flowNodes], stepCatalog.data)) {
    return (
      <div className="graph-fields">
        <strong>平台执行结果</strong>
        <p className="field-note">汇总执行状态和步骤输出，无需配置工作区保留或交付产物。</p>
      </div>
    );
  }
  const workspaceRetention = simplifiedWorkspaceRetention(finish);
  const legacyFinish = [
    'saveWorkspace',
    'workspaceDefinitionId',
    'pathArtifactDefinitionIds',
    'images',
    'requireRelease',
  ].some((field) => Object.hasOwn(finish, field));
  const change = (next: Partial<SimplifiedFinish>) => patch({ finish: { ...finish, ...next } });
  return (
    <fieldset className="graph-fields" data-graph-node-field="finish">
      <legend>交付结果</legend>
      <Field label="工作区保留" hint="控制本次执行目录的清理时机。已登记产物按版本独立保留。">
        <select
          data-graph-node-field="finish.workspaceRetention"
          disabled={!canEdit}
          value={workspaceRetention}
          onChange={(event) =>
            change({ workspaceRetention: event.target.value as SimplifiedWorkspaceRetention })
          }
        >
          {Object.entries(workspaceRetentionLabels).map(([policy, label]) => (
            <option value={policy} key={policy}>
              {label}
            </option>
          ))}
        </select>
      </Field>
      {legacyFinish && (
        <div className="graph-field-card graph-fields">
          <p className="field-note">
            此节点包含旧的登记或发布核对设置。请在「登记产物」中重新选择要保留的产物。
          </p>
          {canEdit && (
            <div>
              <button
                type="button"
                className="button secondary small"
                onClick={() =>
                  patch({ finish: { workspaceRetention, artifacts: finish.artifacts ?? [] } })
                }
              >
                清除旧登记设置
              </button>
            </div>
          )}
        </div>
      )}
      {project.id && (
        <SimplifiedArtifactOutputs
          project={project}
          flowNodes={flowNodes}
          entries={finish.artifacts ?? []}
          canEdit={canEdit}
          change={(artifacts) => change({ artifacts })}
        />
      )}
    </fieldset>
  );
}

function WorkingDirectory({
  id,
  project,
  sources,
  value,
  canEdit,
  change,
}: Pick<NodeSettings, 'project' | 'canEdit'> & {
  id: string;
  sources: SimplifiedSource[];
  value?: string;
  change: (value: string | undefined) => void;
}) {
  if (!canEdit) {
    return (
      <Field label="工作目录">
        <input
          data-graph-node-field={id}
          value={value && value !== '.' ? value : '工作区根'}
          readOnly
        />
      </Field>
    );
  }
  const options = new Set<string>();
  for (const source of sources) {
    const repo = project.repositories.find(({ id }) => id === source.repositoryId);
    const directory = repo && simplifiedSourceDirectory(repo.cloneUrl);
    if (directory) options.add(directory);
  }
  const hint =
    value &&
    value !== '.' &&
    options.size > 0 &&
    ![...options.keys()].some((path) => {
      const configured = value.replace(/^\.\//, '').replace(/\/$/, '');
      return configured === path || configured.startsWith(path + '/');
    });
  return (
    <Field
      label="工作目录"
      hint={
        hint
          ? '此路径不属于当前源码目录。请确认它由上一步生成，或重新选择。'
          : '相对本次工作区。可选择源码目录并填写子目录，留空使用根目录。'
      }
    >
      <EditableCombobox
        data-graph-node-field={id}
        value={value ?? ''}
        options={[{ value: '.', label: '工作区根' }, ...[...options].map((value) => ({ value }))]}
        placeholder="."
        onChange={(next) => change(next || undefined)}
      />
    </Field>
  );
}

export function SimplifiedActionSettings({
  node,
  project,
  canEdit,
  patch,
  sources,
  serviceId,
  selectOperation,
}: NodeSettings & {
  sources: SimplifiedSource[];
  serviceId?: string;
  selectOperation?: (operation: SimplifiedAction) => void;
}) {
  const operation = effectiveNodeType(node);
  const shell = node.shell ?? {};
  const build = node.build ?? {};
  const deploy = node.deploy ?? {};
  const text = (
    id: string,
    label: string,
    value: string | undefined,
    change: (value: string | undefined) => void,
    multiline = false,
    placeholder?: string,
  ) => (
    <SimplifiedText
      id={id}
      label={label}
      value={value}
      canEdit={canEdit}
      change={change}
      multiline={multiline}
      placeholder={placeholder}
    />
  );
  const timeout = (
    id: string,
    value: number | undefined,
    change: (value: number | undefined) => void,
    max = 7200,
    label = '超时（秒）',
  ) => (
    <Field label={label}>
      <input
        data-graph-node-field={id}
        type="number"
        min={1}
        max={max}
        value={value ?? ''}
        placeholder={canEdit ? undefined : '未设置'}
        readOnly={!canEdit}
        onChange={(event) => change(event.target.value ? Number(event.target.value) : undefined)}
      />
    </Field>
  );
  return (
    <div className="graph-inspector-panel graph-fields">
      {serviceId && (operation === 'BUILD' || operation === 'SHELL' || operation === 'CHECK') && (
        <GraphServiceLogHint project={project} serviceId={serviceId} />
      )}
      {canEdit && (
        <div className="graph-fields">
          <p className="graph-action-name">
            <span className="field-note">执行动作</span>
            <strong>{simplifiedNodeLabel(operation)}</strong>
          </p>
          {selectOperation && (
            <details key={node.id + ':' + operation} className="graph-field-card">
              <summary>更换动作</summary>
              <Field label="选择新动作">
                <select
                  data-graph-node-field="operation"
                  value=""
                  onChange={(event) => {
                    const action = event.target.value as GraphNode['type'];
                    if (isSimplifiedAction(action) && action !== operation) selectOperation(action);
                  }}
                >
                  <option value="" disabled>
                    请选择动作
                  </option>
                  {simplifiedNodeGroups.map(({ name, types }) => {
                    const choices = types.filter(
                      (type) => isSimplifiedAction(type) && type !== operation,
                    );
                    return choices.length ? (
                      <optgroup key={name} label={name}>
                        {choices.map((type) => (
                          <option key={type} value={type}>
                            {simplifiedNodeLabel(type)}
                          </option>
                        ))}
                      </optgroup>
                    ) : null;
                  })}
                </select>
              </Field>
            </details>
          )}
        </div>
      )}
      {operation === 'CHECKOUT' && (
        <>
          <p className="field-note">按开始节点配置拉取。</p>
          <Check
            id="checkout.fullClone"
            label="拉取完整 Git 历史"
            value={node.checkout?.fullClone}
            canEdit={canEdit}
            change={(fullClone) => patch({ checkout: { fullClone } })}
          />
        </>
      )}
      {(operation === 'SHELL' || operation === 'CHECK') && (
        <>
          {text(
            'shell.command',
            '命令',
            shell.command,
            (command) => patch({ shell: { ...shell, command } }),
            true,
          )}
          <div className="form-grid">
            <WorkingDirectory
              id="shell.directory"
              project={project}
              sources={sources}
              canEdit={canEdit}
              value={shell.directory}
              change={(directory) => patch({ shell: { ...shell, directory } })}
            />
            {timeout('shell.timeout', shell.timeout, (timeout) =>
              patch({ shell: { ...shell, timeout } }),
            )}
          </div>
          <Check
            id="shell.continueOnFailure"
            label="命令失败后继续执行下游"
            value={shell.continueOnFailure}
            canEdit={canEdit}
            change={(continueOnFailure) =>
              patch({
                shell: {
                  ...shell,
                  continueOnFailure,
                  retry: continueOnFailure ? undefined : shell.retry,
                  reports: continueOnFailure ? undefined : shell.reports,
                },
              })
            }
          />
          {!shell.continueOnFailure && (
            <ReportSettings
              directory={shell.directory}
              canEdit={canEdit}
              reports={shell.reports}
              onChange={(reports) => patch({ shell: { ...shell, reports } })}
            />
          )}
          {operation === 'CHECK' && !shell.continueOnFailure && (
            <RetryPolicy
              key={node.id}
              canEdit={canEdit}
              retry={shell.retry}
              onChange={(retry) => patch({ shell: { ...shell, retry } })}
            />
          )}
        </>
      )}
      {operation === 'BUILD' && (
        <>
          <div className="form-grid">
            <WorkingDirectory
              id="build.repoPath"
              project={project}
              sources={sources}
              canEdit={canEdit}
              value={build.repoPath}
              change={(repoPath) => patch({ build: { ...build, repoPath } })}
            />
            {!canEdit && build.buildImage && (
              <p className="field-note">
                旧版构建环境镜像 · <code>{build.buildImage}</code>
              </p>
            )}
            {timeout('build.timeout', build.timeout, (timeout) =>
              patch({ build: { ...build, timeout } }),
            )}
          </div>
          <Check
            id="build.dockerfilePath"
            label="使用 Dockerfile 构建镜像"
            value={build.dockerfilePath !== undefined}
            canEdit={canEdit}
            change={(enabled) =>
              patch({
                build: {
                  ...build,
                  dockerfilePath: enabled ? 'Dockerfile' : undefined,
                  retry: undefined,
                },
              })
            }
          />
          {build.dockerfilePath === undefined && (
            <RetryPolicy
              key={node.id}
              canEdit={canEdit}
              retry={build.retry}
              onChange={(retry) => patch({ build: { ...build, retry } })}
            />
          )}
          {build.dockerfilePath !== undefined &&
            text(
              'build.dockerfilePath',
              'Dockerfile 路径',
              build.dockerfilePath,
              (dockerfilePath) =>
                patch({ build: { ...build, dockerfilePath: dockerfilePath ?? '' } }),
              false,
              'Dockerfile',
            )}
          {text(
            'build.installCommand',
            '安装命令',
            build.installCommand,
            (installCommand) => patch({ build: { ...build, installCommand } }),
            true,
          )}
          <DependencyCacheSettings
            canEdit={canEdit}
            value={build.dependencyCache}
            onChange={(dependencyCache) => patch({ build: { ...build, dependencyCache } })}
          />
          {text(
            'build.buildCommand',
            '构建命令',
            build.buildCommand,
            (buildCommand) => patch({ build: { ...build, buildCommand } }),
            true,
          )}
          <ReportSettings
            directory={build.repoPath}
            canEdit={canEdit}
            reports={build.reports}
            onChange={(reports) => patch({ build: { ...build, reports } })}
          />
        </>
      )}
      {(operation === 'DEPLOY_ARTIFACT' || operation === 'ROLLBACK_ARTIFACT') && (
        <div className="graph-field-card graph-fields">
          {canEdit ? (
            <p className="field-note">请将此动作更换为「执行命令」，然后填写部署或回滚脚本。</p>
          ) : (
            <p className="field-note">
              历史发布方式 · {deploy.method === 'COMPOSE' ? 'Docker Compose' : '文件发布'}
            </p>
          )}
        </div>
      )}
      {canEdit && (operation === 'HEALTH_CHECK' || operation === 'APPROVAL') && (
        <p className="field-note">
          {operation === 'HEALTH_CHECK'
            ? '请将此动作更换为「检查」，然后填写健康检查命令。'
            : '此动作仅用于历史发布，请在草稿中移除。'}
        </p>
      )}
      {operation === 'HEALTH_CHECK' && !canEdit && (
        <>
          {text(
            'healthCheck.command',
            '健康检查命令',
            node.healthCheck?.command,
            (command) => patch({ healthCheck: { ...node.healthCheck, command } }),
            true,
          )}
          {timeout(
            'healthCheck.timeoutSeconds',
            node.healthCheck?.timeoutSeconds,
            (timeoutSeconds) => patch({ healthCheck: { ...node.healthCheck, timeoutSeconds } }),
            180,
          )}
        </>
      )}
      {((operation === 'APPROVAL' && !canEdit) || operation === 'SOURCE_REVIEW') &&
        timeout(
          'approval.timeoutSeconds',
          node.approval?.timeoutSeconds,
          (timeoutSeconds) => patch({ approval: { ...node.approval, timeoutSeconds } }),
          604800,
        )}
      {operation === 'DELAY' &&
        timeout(
          'delaySeconds',
          node.delaySeconds,
          (delaySeconds) => patch({ delaySeconds }),
          86400,
          '等待（秒）',
        )}
    </div>
  );
}
