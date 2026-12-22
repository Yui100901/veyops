import { PushFilterFields } from './PushFilterFields';
import { ParameterControl } from '../EntryParameters';
import { useState, type FormEvent } from 'react';
import { api, message, post, useResource } from '../../../api';
import { ErrorBanner, Field } from '../../../components';
import { EditableCombobox } from '../../../EditableCombobox';
import type { ProjectDetail } from '../../../models';
import {
  CredentialSelectField,
  useCredentialChoices,
} from '../../infrastructure/CredentialCreateForm';
import { timeZoneOptions } from '../../../time-zone-options';
import type { GraphField } from '../execution-graph-definition';
import { GraphFieldValue } from './ExecutionGraphFields';
import { WorkspaceHistoryInput } from '../run/WorkspaceHistoryInput';
import { GraphCreateResourceLink } from '../GraphCreateResourceLink';
import {
  eventFields,
  triggerChoice,
  triggerChoices,
  triggerDate,
  triggerRequest,
  triggerSourceName,
  type BuildGrant,
  type EventField,
  type ParameterMapping,
  type TriggerChoice,
  type TriggerConfig,
  type TriggerFlow,
  type TriggerPreflight,
  type TriggerRule,
} from './graph-trigger-model';

export function ExecutionGraphTriggerEditor({
  path,
  project,
  startId,
  latestVersion,
  rule,
  flows,
  onPrepareDraft,
  issueHref,
  onCancel,
  onSaved,
}: {
  path: string;
  project: ProjectDetail;
  startId: string;
  latestVersion: number | null;
  rule?: TriggerRule;
  flows: TriggerFlow[];
  onPrepareDraft?: () => Promise<number>;
  issueHref?: (issue: NonNullable<TriggerPreflight['issue']>) => string;
  onCancel: () => void;
  onSaved: (rule: TriggerRule) => void;
}) {
  const [form, setForm] = useState<TriggerConfig>(() => ({
    name: '',
    kind: 'CRON',
    flowId: startId,
    enabled: false,
    cron: '0 2 * * *',
    upstreamStatus: 'SUCCESS',
    ...rule,
    webhookProtocol: rule ? (rule.webhookProtocol ?? 'SIGNED') : 'GITEA',
  }));
  const [result, setResult] = useState<TriggerPreflight>();
  const [error, setError] = useState('');
  const [busy, setBusy] = useState(false);
  const choice = triggerChoice(form);
  const hasSource = choice === 'POLL' || choice === 'WEBHOOK' || choice === 'API';
  const signed = choice === 'WEBHOOK' && form.webhookProtocol === 'SIGNED';
  const start = flows.find(({ id }) => id === startId);
  const requiredArtifacts = start?.requiredArtifacts ?? [];
  function triggerArtifactId(id: string) {
    const mapping = form.parameterMappings?.[id];
    return mapping?.source === 'VALUE' && typeof mapping.value === 'string'
      ? mapping.value
      : undefined;
  }
  const sources = start?.sources?.filter(
    ({ repositoryId, ref }) => repositoryId && (!ref || ref.kind === 'BRANCH'),
  );
  const showSources = sources !== undefined && choice !== 'API' && hasSource;
  const sourceId = form.sourceId ?? (sources?.length === 1 ? sources[0]?.id : undefined);
  const timeZone = useResource<{ timeZone: string }>(
    form.kind === 'CRON' ? '/operation-schedules/time-zone' : null,
  );
  const grants = form.buildGrants ?? [];
  const consumers = start?.consumers ?? [];
  const credentials = useCredentialChoices(signed || grants.length > 0);
  function editGrant(index: number, values: Partial<BuildGrant>) {
    patch({ buildGrants: grants.map((g, i) => (index === i ? { ...g, ...values } : g)) });
  }
  const branches = useResource<{ branches: { name: string }[] }>(
    hasSource && !showSources && form.repositoryId
      ? '/projects/' + project.id + '/repositories/' + form.repositoryId + '/branches'
      : null,
  );
  const startFields = start?.inputs ?? [];
  const fields = startFields.filter(({ runtimeOverride }) => runtimeOverride !== false);
  const upstreamOutputs =
    form.kind === 'UPSTREAM' && form.upstreamStatus === 'SUCCESS'
      ? (flows.find(({ id }) => id === form.upstreamFlowId)?.outputs ?? [])
      : [];
  const tagChoice = form.pushFilter
    ? 'filter'
    : form.tagPattern === undefined
      ? 'branch'
      : form.tagPattern === '*'
        ? 'any'
        : form.tagPattern === 'SEMVER'
          ? 'semver'
          : 'prefix';
  const sourceAllowed = start?.allowedSources?.includes(form.kind) ?? true;
  const valid = Boolean(
    sourceAllowed &&
    (!form.pushFilter ||
      (Object.keys(form.pushFilter).length > 0 && (!form.pushFilter.branches || !grants.length))) &&
    (form.tagPattern === undefined || (showSources && choice === 'WEBHOOK' && form.tagPattern)) &&
    form.name.trim() &&
    (form.kind !== 'CRON' || form.cron?.trim()) &&
    (!signed || form.credentialId) &&
    (!showSources || sources.some(({ id }) => id === sourceId)) &&
    (!start?.useUpstreamArtifact || (choice === 'UPSTREAM' && form.upstreamStatus === 'SUCCESS')) &&
    (form.kind !== 'UPSTREAM' || form.upstreamFlowId),
  );

  function patch(values: Partial<TriggerConfig>) {
    setForm((previous) => ({ ...previous, ...values }));
    setResult(undefined);
    setError('');
  }

  const targetCount = start?.fixedExecutionServerCount;
  const invalidFixedTargets =
    targetCount !== undefined && (!targetCount || (form.kind !== 'UPSTREAM' && targetCount !== 1));
  const fixedTargetHint =
    form.kind === 'UPSTREAM'
      ? '上游触发需要在开始节点配置一台或多台固定的执行服务器。'
      : '此触发方式需要在开始节点配置一台固定的执行服务器。';

  async function check(request: ReturnType<typeof triggerRequest>) {
    const preflight = await post<TriggerPreflight>(path + '/preflight', {
      ...request,
      ...(rule && { triggerId: rule.id }),
    });
    setResult(preflight);
    return preflight;
  }

  async function act(action: 'check' | 'save' | 'enable') {
    if (busy || !valid) return;
    if (invalidFixedTargets && (action !== 'save' || rule?.enabled)) {
      setError(fixedTargetHint);
      return;
    }
    if (start?.requiresHistoryDirectory && (action !== 'save' || rule?.enabled)) {
      setError('此入口需要在运行时手动选择历史目录。配置源码后可启用自动触发。');
      return;
    }
    setBusy(true);
    setError('');
    setResult(undefined);
    try {
      const enabled =
        action === 'enable' ||
        ((action === 'save' || action === 'check') && Boolean(rule?.enabled));
      if (
        (enabled || action === 'check') &&
        requiredArtifacts.some(
          ({ field }) => field.required !== false && !triggerArtifactId(field.id),
        )
      ) {
        setError('请为自动触发选择每项引用产物的版本。');
        return;
      }
      if (grants.length && !enabled && action === 'save') {
        setError('构建凭据仅能在预检已发布入口后启用。请先预检并核对授权范围。');
        return;
      }
      const body = triggerRequest(
        {
          ...form,
          ...(showSources && { sourceId }),
          parameterMappings:
            start?.sources !== undefined
              ? {
                  ...Object.fromEntries(
                    (start.parameters ?? []).flatMap((p) => {
                      const id = 'input:' + p.key;
                      const mapping = form.parameterMappings?.[id];
                      return mapping?.source === 'VALUE' ? [[id, mapping]] : [];
                    }),
                  ),
                  ...Object.fromEntries(
                    requiredArtifacts.flatMap(({ field }) => {
                      const value = triggerArtifactId(field.id);
                      return value ? [[field.id, { source: 'VALUE' as const, value }]] : [];
                    }),
                  ),
                }
              : Object.fromEntries(
                  Object.entries(form.parameterMappings ?? {}).filter(
                    ([id]) =>
                      !startFields.some(
                        (field) => field.id === id && field.runtimeOverride === false,
                      ),
                  ),
                ),
        },
        enabled,
        latestVersion,
      );
      if (action === 'check') {
        await check({ ...body, enabled: !!latestVersion });
        return;
      }
      const expectedGrantHash = result?.grantReview?.digest;
      if (enabled) {
        const preflight = await check(body);
        if (!preflight.eligible) return;
        if (
          grants.length &&
          (!expectedGrantHash || preflight.grantReview?.digest !== expectedGrantHash)
        ) {
          setError('请核对预检中的凭据用途、目标和受信任分支，再次确认后启用。');
          return;
        }
      }
      const draftRevision = !enabled && onPrepareDraft ? await onPrepareDraft() : undefined;
      const request = {
        ...body,
        ...(grants.length && { expectedGrantHash }),
        ...(draftRevision !== undefined && { draftRevision }),
      };
      const saved = rule
        ? await api<TriggerRule>(path + '/' + rule.id, {
            method: 'PATCH',
            body: JSON.stringify(request),
          })
        : await post<TriggerRule>(path, request);
      onSaved(saved);
    } catch (err) {
      setError(message(err));
    } finally {
      setBusy(false);
    }
  }

  function submit(event: FormEvent) {
    event.preventDefault();
    void act('save');
  }

  return (
    <form className="graph-properties graph-trigger-editor" onSubmit={submit}>
      <h4>{rule ? '编辑触发规则' : '添加触发规则'}</h4>
      {invalidFixedTargets && <p className="field-note">{fixedTargetHint}</p>}
      {start?.requiresHistoryDirectory && (
        <p className="field-note">此入口需要在运行时手动选择历史目录。配置源码后可启用自动触发。</p>
      )}
      <ErrorBanner error={error || (signed ? credentials.error : '')} />
      {!sourceAllowed && (
        <p role="alert" className="field-note">
          当前开始节点未允许该来源，请先调整启动来源或选择其他规则类型。
        </p>
      )}
      <fieldset disabled={busy}>
        <div className="form-grid">
          <Field label="规则名称">
            <input
              required
              maxLength={100}
              value={form.name}
              onChange={(e) => patch({ name: e.target.value })}
            />
          </Field>
          <Field label="触发方式">
            <select
              value={choice}
              onChange={(event) => {
                const next = event.target.value as TriggerChoice;
                const cronMode = next === 'RUN' || next === 'POLL' ? next : undefined;
                patch({
                  kind: cronMode ? 'CRON' : (next as 'WEBHOOK' | 'UPSTREAM' | 'API'),
                  cronMode,
                  parameterMappings: {},
                  webhookProtocol: next === 'WEBHOOK' ? 'GITEA' : undefined,
                  sourceId: undefined,
                  repositoryId: undefined,
                  ref: undefined,
                  refPrefix: undefined,
                  tagPattern: undefined,
                  pushFilter: undefined,
                });
              }}
            >
              {Object.entries(triggerChoices)
                .filter(([value]) => value !== 'API' || rule?.kind === 'API')
                .map(([value, name]) => (
                  <option key={value} value={value}>
                    {name}
                  </option>
                ))}
            </select>
          </Field>
          {form.kind === 'CRON' && (
            <>
              <Field label="Cron 表达式" hint="五段表达式，例如每天凌晨两点 0 2 * * *。">
                <input
                  required
                  value={form.cron ?? ''}
                  maxLength={160}
                  onChange={(e) => patch({ cron: e.target.value })}
                />
              </Field>
              <Field
                label="时区"
                hint={
                  timeZone.data
                    ? '系统默认 · ' + timeZone.data.timeZone
                    : '填写 IANA 时区，例如 Asia/Shanghai。'
                }
              >
                <EditableCombobox
                  value={form.timeZone ?? ''}
                  options={timeZoneOptions}
                  maxLength={80}
                  placeholder={timeZone.data?.timeZone ?? '系统默认'}
                  onChange={(value) => patch({ timeZone: value })}
                />
              </Field>
            </>
          )}
          {choice === 'WEBHOOK' && (
            <Field label="Webhook 协议">
              <select
                value={form.webhookProtocol ?? 'GITEA'}
                onChange={(e) =>
                  patch({
                    webhookProtocol: e.target.value as TriggerConfig['webhookProtocol'],
                    pushFilter: undefined,
                  })
                }
              >
                <option value="GITEA">Gitea 原生签名</option>
                <option value="BEARER">通用 HTTP 令牌</option>
                {rule?.kind === 'WEBHOOK' &&
                  (!rule.webhookProtocol || rule.webhookProtocol === 'SIGNED') && (
                    <option value="SIGNED">维序签名</option>
                  )}
              </select>
            </Field>
          )}
          {signed && (
            <CredentialSelectField
              label="签名凭据"
              hint="使用至少 32 字节的共享密钥。"
              types={['CUSTOM_SECRET']}
              onCreated={(item) => {
                credentials.includeCreated(item);
                patch({ credentialId: item.id });
              }}
              required
              value={form.credentialId ?? ''}
              onChange={(e) => patch({ credentialId: e.target.value || undefined })}
            >
              <option value="">请选择凭据</option>
              {credentials.data
                ?.filter(({ type, status }) => type === 'CUSTOM_SECRET' && status === 'ACTIVE')
                .map(({ id, name }) => (
                  <option value={id} key={id}>
                    {name}
                  </option>
                ))}
            </CredentialSelectField>
          )}
          {form.kind === 'UPSTREAM' && (
            <>
              <Field label="上游执行流">
                <select
                  required
                  value={form.upstreamFlowId ?? ''}
                  onChange={(e) =>
                    patch({
                      upstreamFlowId: e.target.value,
                      parameterMappings: Object.fromEntries(
                        Object.entries(form.parameterMappings ?? {}).filter(
                          ([, value]) => value.source !== 'UPSTREAM_OUTPUT',
                        ),
                      ),
                    })
                  }
                >
                  <option value="">请选择上游执行流</option>
                  {flows
                    .filter(({ id }) => id !== startId)
                    .map(({ id, name }) => (
                      <option value={id} key={id}>
                        {name}
                      </option>
                    ))}
                  {form.upstreamFlowId && !flows.some(({ id }) => id === form.upstreamFlowId) && (
                    <option value={form.upstreamFlowId} disabled>
                      当前图中没有此上游入口
                    </option>
                  )}
                </select>
              </Field>
              <Field label="完成条件">
                <select
                  value={form.upstreamStatus ?? 'SUCCESS'}
                  onChange={(e) =>
                    patch({
                      upstreamStatus: e.target.value as TriggerConfig['upstreamStatus'],
                      parameterMappings:
                        e.target.value === 'SUCCESS'
                          ? form.parameterMappings
                          : Object.fromEntries(
                              Object.entries(form.parameterMappings ?? {}).filter(
                                ([, value]) => value.source !== 'UPSTREAM_OUTPUT',
                              ),
                            ),
                    })
                  }
                >
                  <option value="SUCCESS">上游成功</option>
                  <option value="FAILED">上游失败</option>
                  <option value="ANY">任意结束结果</option>
                </select>
              </Field>
            </>
          )}
          {showSources && choice === 'WEBHOOK' && (
            <>
              <Field
                label="推送范围"
                hint={
                  form.tagPattern !== undefined
                    ? '只响应匹配的标签，检出该标签指向的提交。手动运行沿用开始节点的配置。'
                    : undefined
                }
              >
                <select
                  value={tagChoice}
                  onChange={(event) =>
                    patch({
                      pushFilter: event.target.value === 'filter' ? {} : undefined,
                      tagPattern: (
                        { branch: undefined, any: '*', semver: 'SEMVER', prefix: '' } as Record<
                          string,
                          string | undefined
                        >
                      )[event.target.value],
                      ref: undefined,
                      refPrefix: undefined,
                    })
                  }
                >
                  <option value="branch">开始节点的分支</option>
                  {form.webhookProtocol === 'GITEA' && (
                    <option value="filter">指定分支和变更路径</option>
                  )}
                  <option value="any">全部 Git 标签</option>
                  <option value="prefix">按标签名前缀</option>
                  <option value="semver">语义化版本标签（如 v1.2.3）</option>
                </select>
              </Field>
              {form.pushFilter && (
                <PushFilterFields
                  key={sourceId}
                  fixed={sources.find((s) => s.id === sourceId)?.ref?.value ?? ''}
                  value={form.pushFilter}
                  onChange={(pushFilter) => patch({ pushFilter })}
                />
              )}
              {tagChoice === 'prefix' && (
                <Field
                  label="标签名前缀"
                  hint="按原样匹配，区分大小写。无需填写 refs/tags/ 或通配符。"
                >
                  <input
                    required
                    maxLength={200}
                    value={form.tagPattern?.slice(0, -1) ?? ''}
                    placeholder="release-"
                    onChange={(event) =>
                      patch({ tagPattern: event.target.value ? event.target.value + '*' : '' })
                    }
                  />
                </Field>
              )}
            </>
          )}
          {showSources && (
            <Field
              label="源码来源"
              hint={
                form.pushFilter
                  ? '过滤条件仅适用于选定的源码项。切换来源后请再次核对允许分支。'
                  : form.tagPattern === undefined
                    ? '从开始节点选择要跟踪的分支。'
                    : '选择接收标签事件的项目仓库。'
              }
            >
              <select
                value={sourceId ?? ''}
                onChange={(event) =>
                  patch({
                    sourceId: event.target.value || undefined,
                    repositoryId: undefined,
                    ref: undefined,
                    refPrefix: undefined,
                  })
                }
              >
                <option value="">请选择源码来源</option>
                {sources.map(({ id, repositoryId, ref }) => (
                  <option key={id} value={id}>
                    {triggerSourceName(project, repositoryId)}
                    {form.tagPattern === undefined && ' · ' + (ref?.value || '仓库默认分支')}
                  </option>
                ))}
              </select>
              {!sources.length && <p className="field-note">请先在开始节点加入跟踪分支的源码。</p>}
            </Field>
          )}
          {hasSource && !showSources && (
            <>
              <div className="graph-start-resource">
                <Field label="仓库">
                  <select
                    value={form.repositoryId ?? ''}
                    onChange={(e) => patch({ repositoryId: e.target.value || undefined })}
                  >
                    <option value="">
                      {signed || form.kind === 'API' ? '按现有过滤规则' : '继承执行流配置'}
                    </option>
                    {project.repositories.map(({ id, name }) => (
                      <option value={id} key={id}>
                        {name}
                      </option>
                    ))}
                    {form.repositoryId &&
                      !project.repositories.some(({ id }) => id === form.repositoryId) && (
                        <option value={form.repositoryId} disabled>
                          仓库已不可用
                        </option>
                      )}
                  </select>
                </Field>
                <GraphCreateResourceLink project={project} resource="repositories" />
              </div>
              {signed || form.kind === 'API' ? (
                <Field label="Git 引用前缀" hint="如 refs/heads/main，留空接收全部。">
                  <input
                    maxLength={220}
                    value={form.refPrefix ?? ''}
                    onChange={(e) => patch({ refPrefix: e.target.value })}
                  />
                </Field>
              ) : (
                <Field label="分支" hint="留空继承执行流的分支。">
                  <EditableCombobox
                    maxLength={256}
                    value={(form.ref ?? '').replace(/^refs\/heads\//, '')}
                    options={branches.data?.branches?.map(({ name }) => ({ value: name })) ?? []}
                    onChange={(value) =>
                      patch({
                        ref: value
                          ? 'refs/heads/' + value.replace(/^refs\/heads\//, '')
                          : undefined,
                      })
                    }
                  />
                </Field>
              )}
            </>
          )}
        </div>
        {choice === 'POLL' && (
          <label className="checkbox-row">
            <input
              type="checkbox"
              checked={form.buildOnFirstObservation ?? false}
              onChange={(e) => patch({ buildOnFirstObservation: e.target.checked })}
            />
            首次检查立即构建
          </label>
        )}
        {start?.useUpstreamArtifact && (
          <p className="field-note">此执行流使用上游产物，触发条件选择“上游成功”。</p>
        )}
        {start?.parameters?.map((param) => {
          const id = 'input:' + param.key;
          const mapping = form.parameterMappings?.[id];
          return (
            <ParameterControl
              key={id}
              param={param}
              disabled={busy}
              value={mapping?.source === 'VALUE' ? mapping.value : undefined}
              change={(value) => {
                const parameterMappings = { ...form.parameterMappings };
                if (value === undefined) delete parameterMappings[id];
                else parameterMappings[id] = { source: 'VALUE', value };
                patch({ parameterMappings });
              }}
            />
          );
        })}
        {requiredArtifacts.map(({ field, ...scope }) =>
          field.id === 'workspaceArtifactId' ? (
            <details
              key={field.id}
              className="graph-field-card"
              open={triggerArtifactId(field.id) ? true : undefined}
            >
              <summary>从固定历史工作区重建（可选）</summary>
              <WorkspaceHistoryInput
                required={false}
                projectId={project.id}
                projectName={project.name}
                value={triggerArtifactId(field.id)}
                change={(value) => {
                  const parameterMappings = { ...form.parameterMappings };
                  if (value) parameterMappings[field.id] = { source: 'VALUE', value };
                  else delete parameterMappings[field.id];
                  patch({ parameterMappings });
                }}
              />
              {triggerArtifactId(field.id) && (
                <button
                  type="button"
                  className="button secondary small"
                  onClick={() => {
                    const parameterMappings = { ...form.parameterMappings };
                    delete parameterMappings[field.id];
                    patch({ parameterMappings });
                  }}
                >
                  改用源码检出
                </button>
              )}
            </details>
          ) : (
            <div className="graph-fields" key={field.id}>
              {field.id !== 'artifactId' && <strong>{field.name}</strong>}
              <GraphFieldValue
                project={project}
                field={field}
                scope={scope}
                value={triggerArtifactId(field.id)}
                artifactInstancesOnly
                change={(value) => {
                  const parameterMappings = { ...form.parameterMappings };
                  if (typeof value === 'string')
                    parameterMappings[field.id] = { source: 'VALUE', value };
                  else delete parameterMappings[field.id];
                  patch({ parameterMappings });
                }}
              />
            </div>
          ),
        )}
        {start?.sources === undefined && Boolean(fields.length) && (
          <details className="graph-field-card" open={form.kind === 'UPSTREAM' || undefined}>
            <summary>高级参数映射</summary>
            <div className="graph-fields">
              <p className="field-note">
                参数默认继承开始节点。需要覆盖时，可选择固定值或对应的事件字段。
              </p>
              {fields.map((field) => (
                <TriggerParameterField
                  key={field.id}
                  field={field}
                  project={project}
                  choice={choice}
                  upstreamOutputs={upstreamOutputs}
                  value={form.parameterMappings?.[field.id]}
                  change={(mapping) => {
                    const next = { ...form.parameterMappings };
                    if (mapping) next[field.id] = mapping;
                    else delete next[field.id];
                    patch({ parameterMappings: next });
                  }}
                />
              ))}
            </div>
          </details>
        )}
        {latestVersion && (!!consumers.length || !!grants.length) && (
          <details className="graph-field-card">
            <summary>自动构建凭据 · {grants.length} 项</summary>
            <p className="field-note">
              仅授权已发布入口的指定步骤。请使用独立构建账号和专用凭据，同一系统账号下的代码能读取进程环境。请勿在此主机执行不可信代码，勿使用生产凭据。暂停规则会撤销授权。
            </p>
            {grants.map((grant, i) => {
              const choices =
                credentials.data?.filter(
                  (c) =>
                    c.status === 'ACTIVE' &&
                    [
                      'USERNAME_PASSWORD',
                      'API_KEY',
                      'API_SECRET',
                      'CUSTOM_SECRET',
                      'SSH_KEY',
                    ].includes(c.type),
                ) ?? [];
              const kind = choices.find((c) => c.id === grant.credentialId)?.type;
              return (
                <fieldset className="graph-fields" key={i}>
                  <legend>凭据 {i + 1}</legend>
                  <Field label="专用凭据">
                    <select
                      value={grant.credentialId}
                      onChange={(e) => {
                        const id = e.target.value;
                        const type = choices.find((c) => c.id === id)?.type;
                        editGrant(i, {
                          credentialId: id,
                          delivery:
                            type === 'SSH_KEY'
                              ? 'SSH_KEY_FILE'
                              : type === 'USERNAME_PASSWORD'
                                ? 'PASSWORD'
                                : 'VALUE',
                        });
                      }}
                    >
                      <option value="">请选择凭据</option>
                      {choices.map((c) => (
                        <option key={c.id} value={c.id}>
                          {c.name} · {c.type}
                        </option>
                      ))}
                    </select>
                  </Field>
                  <Field label="消费步骤">
                    <select
                      value={consumers.findIndex(
                        (c) => c.nodeId === grant.nodeId && c.step === grant.step,
                      )}
                      onChange={(e) => {
                        const node = consumers[Number(e.target.value)];
                        if (node) editGrant(i, { nodeId: node.nodeId, step: node.step });
                      }}
                    >
                      <option value="-1" disabled>
                        请选择步骤
                      </option>
                      {consumers.map((c, index) => (
                        <option key={index} value={index}>
                          {c.label}
                        </option>
                      ))}
                    </select>
                  </Field>
                  <Field label="提供方式">
                    <select
                      value={grant.delivery}
                      onChange={(e) =>
                        editGrant(i, { delivery: e.target.value as BuildGrant['delivery'] })
                      }
                    >
                      {kind === 'SSH_KEY' ? (
                        <option value="SSH_KEY_FILE">临时 SSH 身份文件</option>
                      ) : kind === 'USERNAME_PASSWORD' ? (
                        <>
                          <option value="USERNAME">账号</option>
                          <option value="PASSWORD">密码</option>
                        </>
                      ) : (
                        <>
                          <option value="VALUE">临时环境变量</option>
                          <option value="FILE">只读临时文件路径</option>
                        </>
                      )}
                    </select>
                  </Field>
                  <Field label="变量名">
                    <input
                      placeholder="如 DEPENDENCY_TOKEN"
                      value={grant.key}
                      onChange={(e) => editGrant(i, { key: e.target.value })}
                    />
                  </Field>
                  <Field label="授权用途">
                    <input
                      value={grant.purpose}
                      maxLength={500}
                      placeholder="如 下载内部依赖"
                      onChange={(e) => editGrant(i, { purpose: e.target.value })}
                    />
                  </Field>
                  <button
                    type="button"
                    className="text-button"
                    onClick={() => patch({ buildGrants: grants.filter((_, idx) => i !== idx) })}
                  >
                    移除此授权
                  </button>
                </fieldset>
              );
            })}
            <button
              type="button"
              className="button secondary small"
              disabled={grants.length >= 12 || !consumers.length}
              onClick={() =>
                patch({
                  buildGrants: [
                    ...grants,
                    {
                      credentialId: '',
                      key: '',
                      purpose: '',
                      delivery: 'VALUE',
                      nodeId: consumers[0].nodeId,
                      step: consumers[0].step,
                    },
                  ],
                })
              }
            >
              添加凭据授权
            </button>
          </details>
        )}
        {result && (
          <div className="graph-properties graph-trigger-preflight" role="status">
            {result.issue ? (
              <div>
                <strong>预检阻塞</strong>
                <p>{result.issue.message}</p>
                {result.issue.nodeId && issueHref && (
                  <a className="button secondary small" href={issueHref(result.issue)}>
                    定位问题
                  </a>
                )}
              </div>
            ) : (
              <p>
                {result.eligible && result.version
                  ? '预检通过 · 已发布 v' + result.version
                  : '发布可运行的执行流后可以启用。'}
              </p>
            )}
            {result.checkout && (
              <p>
                生效来源 · {triggerSourceName(project, result.checkout.repositoryId)} ·{' '}
                <code>{result.checkout.ref}</code>
              </p>
            )}
            {result.grantReview && (
              <div>
                <strong>核对专用构建授权 · v{result.grantReview.version}</strong>
                <p>
                  {triggerSourceName(project, result.grantReview.repositoryId)} ·{' '}
                  {result.grantReview.ref}
                </p>
                <p>目标服务器 · {result.grantReview.serverIds.join('、')}</p>
                {grants.map((g, i) => (
                  <p key={i}>
                    {credentials.data?.find((c) => c.id === g.credentialId)?.name} →{' '}
                    {consumers.find((c) => c.nodeId === g.nodeId && c.step === g.step)?.label} ·{' '}
                    {g.key} · {g.purpose}
                  </p>
                ))}
                <small>凭据轮换、入口或目标变化后须重新确认。</small>
              </div>
            )}
            {Boolean(result.nextTimes?.length) && (
              <div>
                <strong>未来三个时点{result.timeZone ? ' · ' + result.timeZone : ''}</strong>
                <ol>
                  {result.nextTimes.map((time) => (
                    <li key={time}>{triggerDate(time, result.timeZone)}</li>
                  ))}
                </ol>
              </div>
            )}
          </div>
        )}
        <div className="heading-actions">
          <button type="submit" className="button primary" disabled={!valid}>
            {busy ? '处理中…' : rule?.enabled ? '预检并保存' : '保存草稿'}
          </button>
          <button
            type="button"
            className="button secondary"
            disabled={!valid}
            onClick={() => void act('check')}
          >
            预检
          </button>
          {!rule?.enabled && latestVersion && (
            <button
              type="button"
              className="button secondary"
              disabled={!valid}
              onClick={() => void act('enable')}
            >
              预检并启用
            </button>
          )}
          <button type="button" className="button secondary" onClick={onCancel}>
            取消编辑
          </button>
        </div>
      </fieldset>
    </form>
  );
}

function TriggerParameterField({
  project,
  field,
  choice,
  upstreamOutputs,
  value,
  change,
}: {
  project: ProjectDetail;
  field: GraphField;
  choice: TriggerChoice;
  upstreamOutputs: GraphField[];
  value?: ParameterMapping;
  change: (value?: ParameterMapping) => void;
}) {
  const hasSource = choice === 'POLL' || choice === 'WEBHOOK' || choice === 'API';
  const supported: EventField[] = [];
  if (!field.multiple) {
    if (field.type === 'NUMBER' && (choice === 'RUN' || choice === 'POLL'))
      supported.push('scheduledAt');
    if (field.type === 'TEXT') {
      supported.push('eventId');
      if (hasSource) supported.push('commit', 'ref');
      if (choice === 'UPSTREAM') supported.push('upstreamRunId', 'upstreamStatus');
    }
    if (hasSource && field.type === 'REPOSITORY') supported.push('repository');
    if (hasSource && field.type === 'GIT_REF') supported.push('commit', 'ref');
  }
  const outputs = upstreamOutputs.filter(
    (source) =>
      !['CREDENTIAL', 'WORKSPACE', 'VARIABLES'].includes(source.type) &&
      source.type === field.type &&
      Boolean(source.multiple) === Boolean(field.multiple) &&
      (!field.artifactType || !source.artifactType || source.artifactType === field.artifactType),
  );
  const selected =
    value?.source === 'EVENT'
      ? value.field
      : value?.source === 'VALUE'
        ? 'constant'
        : value?.source === 'UPSTREAM_OUTPUT'
          ? 'output:' + value.fieldId
          : '';
  return (
    <div className="graph-field-card graph-fields">
      <Field label={field.name + (field.required ? '（必填）' : '')}>
        <select
          value={selected}
          onChange={(event) => {
            const id = event.target.value;
            if (id === 'constant') change({ source: 'VALUE', value: field.defaultValue ?? '' });
            else if (id.startsWith('output:'))
              change({ source: 'UPSTREAM_OUTPUT', fieldId: id.slice(7) });
            else if (supported.includes(id as EventField))
              change({ source: 'EVENT', field: id as EventField });
            else change(undefined);
          }}
        >
          <option value="">采用开始节点默认规则</option>
          <option value="constant">设置固定值</option>
          {value?.source === 'UPSTREAM_OUTPUT' &&
            !outputs.some(({ id }) => id === value.fieldId) && (
              <option value={selected} disabled>
                原有上游输出不可用
              </option>
            )}
          {supported.map((id) => (
            <option value={id} key={id}>
              {eventFields[id]}
            </option>
          ))}
          {outputs.map(({ id, name }) => (
            <option value={'output:' + id} key={id}>
              上游最终输出 · {name}
            </option>
          ))}
        </select>
      </Field>
      {value?.source === 'VALUE' && (
        <GraphFieldValue
          project={project}
          field={{ ...field, name: '触发参数值' }}
          value={value.value}
          change={(next) => change({ source: 'VALUE', value: next })}
          checkRequired
        />
      )}
    </div>
  );
}
