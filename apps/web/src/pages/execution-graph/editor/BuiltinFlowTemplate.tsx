import { useRef, useState, type FormEvent } from 'react';
import { ApiError, message, post } from '../../../api';
import { ErrorBanner, Field, Loading } from '../../../components';
import type { ProjectDetail } from '../../../models';
import { useModule } from '../../../modules';
import { askForTemplate } from '../../ai/agent-template';
import { BatchTargetPicker, useBatchTargetResources } from '../../operations/CompactTargetPicker';
import {
  artifactDefinitionLabel,
  useProjectArtifactDefinitions,
  type ArtifactDefinition,
} from '../../projects/delivery/ArtifactDefinitionPicker';
import type {
  GraphCanvas,
  GraphFlowExpansion,
  GraphFlowTemplate,
} from '../execution-graph-definition';
import {
  simplifiedSourceDirectory,
  simplifiedArtifactSourceLabels,
  type SimplifiedGitRef,
} from '../simplified-flow';
import { GraphFieldValue } from './ExecutionGraphFields';
import type { TriggerConfig } from './graph-trigger-model';

type Preview = GraphFlowExpansion & {
  targetReview?: { serverId: string; protected: boolean; automaticGrantRequired: boolean }[];
  previewKey: string;
  triggers?: TriggerConfig[];
};

function deployment(index: number, serviceId = '') {
  return {
    name: '部署 ' + index,
    serverIds: [] as string[],
    serviceId,
    verification: '',
    ids: [] as string[],
    command: '',
  };
}

function Artifacts({
  options,
  ids,
  change,
  label,
}: {
  options: ArtifactDefinition[];
  ids: string[];
  change: (ids: string[]) => void;
  label: string;
}) {
  return (
    <fieldset className="graph-field-card">
      <legend>{label}</legend>
      <div className="flow-template-choices">
        {!options.length && (
          <p className="field-note">暂无可选项，请先检查项目产物定义和上游登记。</p>
        )}
        {options.map((item) => (
          <label key={item.id} className="checkbox-row">
            <input
              type="checkbox"
              checked={ids.includes(item.id)}
              onChange={(e) =>
                change(e.target.checked ? [...ids, item.id] : ids.filter((id) => id !== item.id))
              }
            />
            <span>
              {artifactDefinitionLabel(item)} · {item.kind} ·{' '}
              <code>{item.environmentVariable}</code>
            </span>
          </label>
        ))}
      </div>
    </fieldset>
  );
}

export function BuiltinFlowTemplate({
  quick,
  reloadDraft,
  template,
  project,
  path,
  canvas,
  revision,
  dirty,
  busy,
  isAdmin,
  setBusy,
  back,
  copy,
  close,
  applied,
}: {
  quick?: { serviceId?: string; primary?: { repositoryId: string; repoPath: string } };
  reloadDraft?: () => Promise<boolean>;
  template: GraphFlowTemplate;
  project: ProjectDetail;
  path: string;
  canvas: GraphCanvas;
  revision: number;
  dirty: boolean;
  busy: boolean;
  isAdmin: boolean;
  setBusy: (value: boolean) => void;
  back: () => void;
  copy: (seed: Preview) => void;
  close: () => void;
  applied: (id: string) => void;
}) {
  const id = template.id;
  const history = id === 'HISTORY_DEPLOY';
  const existing = id === 'FROM_UPSTREAM';
  const split = id === 'SPLIT_DEPLOY';
  const distribute = split || id === 'BUILD_DISTRIBUTE';
  const parallel = id === 'PARALLEL_DEPLOY';
  const builds = !history && !existing;
  const deploys = id !== 'BUILD_ONLY' && !distribute;
  const needsAdmin = (existing || distribute) && !isAdmin;
  const hasAI = useModule('ai');
  const [name, setName] = useState(distribute ? '构建' : template.name);
  const [repositoryId, setRepo] = useState(
    builds
      ? (project.repositories.find((r) => r.id === quick?.primary?.repositoryId)?.id ??
          (project.repositories.length === 1 ? project.repositories[0].id : ''))
      : '',
  );
  const [ref, setRef] = useState<SimplifiedGitRef>();
  const [serviceId, setService] = useState(deploys ? (quick?.serviceId ?? '') : '');
  const [directory, setDirectory] = useState(() => {
    if (!repositoryId || repositoryId !== quick?.primary?.repositoryId) return '';
    const source = project.repositories.find((r) => r.id === repositoryId);
    const root = source && simplifiedSourceDirectory(source.cloneUrl);
    const sub = quick.primary.repoPath;
    return root && sub && sub !== '.' ? [root, sub].join('/') : '';
  });
  const [verification, setVerification] = useState('');
  const [conflict, setConflict] = useState(false);
  const checks = (command: string) =>
    command.trim() ? [{ name: '部署后业务检查', command }] : undefined;
  const verifyField = (value: string, change: (cmd: string) => void) => (
    <Field
      label="部署后业务检查（可选）"
      hint="生成独立检查并作为本次业务验证。未选服务时使用共享范围 project-default，请在发布前核对。失败请返回非零退出码，不要填写凭据。"
    >
      <textarea rows={2} value={value} onChange={(e) => change(e.target.value)} />
    </Field>
  );
  const [serverIds, setServers] = useState<string[]>([]);
  const [artifactIds, setArtifacts] = useState<string[]>([]);
  const [buildCommand, setBuild] = useState('');
  const [dockerfilePath, setFile] = useState('');
  const [otherCommand, setOther] = useState('');
  const [check, setCheck] = useState('');
  const [deployCommand, setDeploy] = useState('');
  const [routes, setRoutes] = useState(() =>
    split
      ? [deployment(1, quick?.serviceId), deployment(2, quick?.serviceId)]
      : [deployment(1, quick?.serviceId)],
  );
  const [preview, setPreview] = useState<Preview>();
  const [error, setError] = useState('');
  const pending = useRef(false);
  const targets = useBatchTargetResources();
  const definitions = useProjectArtifactDefinitions(project.id);
  const producers = canvas.endpoints.flatMap(({ startId, endId }) => {
    const outputs = canvas.nodes.find((n) => n.id === endId)?.finish?.artifacts;
    const start = canvas.nodes.find((n) => n.id === startId);
    return outputs?.length && start ? [{ start, outputs }] : [];
  });
  const [upstream, setUpstream] = useState(
    quick && existing && producers.length === 1 ? producers[0].start.id : '',
  );
  const upstreamOutputs = producers.find((p) => p.start.id === upstream)?.outputs;
  const available = (definitions.data ?? []).filter(
    (a) =>
      !existing ||
      upstreamOutputs?.some(({ artifactDefinitionId }) => artifactDefinitionId === a.id),
  );
  const selected = available.filter((a) => artifactIds.includes(a.id));
  const image = selected.filter((a) => a.kind === 'DOCKER_IMAGE');
  const label = (key: string) => definitions.data?.find((a) => a.id === key)?.name ?? key;
  const selectedName = (key: string) =>
    targets.servers.data?.find((s) => s.id === key)?.name ?? key;
  function patchRoute(index: number, patch: Partial<ReturnType<typeof deployment>>) {
    setRoutes(routes.map((r, i) => (i === index ? { ...r, ...patch } : r)));
  }
  function service(value: string, onChange: (id: string) => void) {
    return (
      <details>
        <summary>
          {project.services.find((s) => s.id === value)?.name ?? '关联服务（可选）'}
        </summary>
        <Field label="关联服务">
          <select value={value} onChange={(e) => onChange(e.target.value)}>
            <option value="">不关联</option>
            {project.services.map((s) => (
              <option key={s.id} value={s.id}>
                {s.name}
              </option>
            ))}
          </select>
        </Field>
      </details>
    );
  }
  function servers(
    label: string,
    ids: string[],
    onChange: (ids: string[]) => void,
    single = false,
  ) {
    return (
      <div className="graph-fields">
        <BatchTargetPicker
          resources={targets}
          fixedServers
          disabled={busy}
          maxServers={single ? 1 : 100}
          label={label}
          selection={{ serverIds: ids }}
          onChange={(v) => onChange(v.serverIds ?? [])}
        />
        {!!ids.length && <p className="field-note">{ids.map(selectedName).join('、')}</p>}
      </div>
    );
  }
  const bindings = {
    ...(repositoryId && { repositoryId, ref }),
    ...(serviceId && { serviceId }),
    serverIds,
    ...(builds
      ? { artifactIds }
      : {
          artifactInputs: artifactIds.map((artifactDefinitionId) => ({
            artifactDefinitionId,
            source: existing ? 'UPSTREAM' : 'RUN_PARAMETER',
          })),
        }),
    ...(existing &&
      upstream && {
        triggers: [
          {
            kind: 'UPSTREAM',
            name: '上游构建成功',
            upstreamFlowId: upstream,
            upstreamStatus: 'SUCCESS',
          },
        ],
      }),
  };
  const downstream = routes.map((route) => ({
    serverIds: route.serverIds,
    serviceId: route.serviceId || undefined,
    artifactSlugs: selected.filter((a) => !split || route.ids.includes(a.id)).map((a) => a.slug),
  }));
  function ask() {
    // Exclude executable text, free-form labels and unrelated project data.
    askForTemplate(project.id, id, { ...bindings, ...(distribute && { downstream }) });
    close();
  }
  function parameters() {
    return {
      name,
      ...bindings,
      ...(parallel
        ? {
            parallel: [buildCommand, otherCommand].map((command, i) => ({
              name: i ? '后端' : '前端',
              steps: [
                { kind: 'BUILD', name: '构建', command, directory: directory.trim() || undefined },
              ],
            })),
            steps: [{ kind: 'CHECK', name: '汇合检查', command: check }],
          }
        : builds && directory.trim()
          ? {
              steps: [
                {
                  kind: 'BUILD',
                  name: '构建',
                  directory: directory.trim(),
                  command: buildCommand || undefined,
                  dockerfilePath: image.length === 1 ? dockerfilePath || undefined : undefined,
                },
              ],
            }
          : {
              buildCommand: buildCommand || undefined,
              dockerfilePath: image.length === 1 ? dockerfilePath || undefined : undefined,
            }),
      ...(deploys && { deployCommand, postDeployChecks: checks(verification) }),
      ...(distribute && {
        downstream: routes.map((r, i) => ({
          ...downstream[i],
          name: r.name,
          deployCommand: r.command,
          postDeployChecks: checks(r.verification),
        })),
      }),
    };
  }
  async function submit(e: FormEvent) {
    e.preventDefault();
    if (pending.current || dirty || needsAdmin || conflict) return;
    pending.current = true;
    setBusy(true);
    setError('');
    try {
      const body = { expectedRevision: revision, templateId: id, parameters: parameters() };
      if (preview) {
        const result = await post<{ startId: string }>(path + '/draft/templates/append', {
          ...body,
          previewKey: preview.previewKey,
        });
        applied(result.startId);
      } else {
        setPreview(await post<Preview>(path + '/draft/templates/preview', body));
      }
    } catch (err) {
      if (err instanceof ApiError && err.status === 409) {
        setConflict(true);
        setPreview(undefined);
      }
      setError(message(err));
    } finally {
      pending.current = false;
      setBusy(false);
    }
  }
  return (
    <form onSubmit={(event) => void submit(event)} aria-busy={busy}>
      <div className="form-body flow-template-body">
        <h3>{template.name}</h3>
        <p className="field-note">{template.description}</p>
        {dirty && <p role="status">请先保存或重新载入当前草稿，再预览和追加模板。</p>}
        {needsAdmin && <p role="status">添加含自动触发规则的模板需要管理员权限。</p>}
        {quick && !preview && (
          <>
            {builds && !project.repositories.length && (
              <p className="field-note">
                没有项目仓库，可在工作区执行命令，或先
                <a className="text-link" href={'#/projects/' + project.id + '/repositories'}>
                  登记仓库
                </a>
                。
              </p>
            )}
            {!targets.servers.loading && !targets.servers.data?.length && (
              <p role="status">暂无可用服务器，请管理员在服务器列表登记主机并确认 SSH 身份。</p>
            )}
            {!definitions.loading && !definitions.data?.length && (
              <p className="field-note">
                跨机交付和历史部署需要先
                <a className="text-link" href={'#/projects/' + project.id + '/artifacts'}>
                  登记产物定义
                </a>
                。
              </p>
            )}
            {existing && !producers.length && (
              <p role="status">请先选择「仅构建」并登记输出，保存草稿后再创建下游。</p>
            )}
            {builds && quick.primary && repositoryId !== quick.primary.repositoryId && (
              <p role="status">当前未使用关联服务的主仓库，请核对源码选择。</p>
            )}
            <ErrorBanner error={targets.servers.error} retry={targets.servers.reload} />
          </>
        )}
        {definitions.loading && <Loading />}
        <ErrorBanner error={definitions.error} retry={definitions.reload} />
        {!preview ? (
          <fieldset className="graph-fields" disabled={busy}>
            <Field label={distribute ? '构建入口名称' : '入口名称'} required>
              <input
                required
                maxLength={100}
                value={name}
                onChange={(e) => setName(e.target.value)}
              />
            </Field>
            {existing && (
              <Field label="上游构建入口" required>
                <select
                  required
                  value={upstream}
                  onChange={(e) => {
                    setUpstream(e.target.value);
                    setArtifacts([]);
                  }}
                >
                  <option value="">
                    {producers.length ? '选择已登记产物的入口' : '当前草稿没有登记产物的入口'}
                  </option>
                  {producers.map(({ start }) => (
                    <option key={start.id} value={start.id}>
                      {start.name}
                    </option>
                  ))}
                </select>
              </Field>
            )}
            {servers(
              distribute
                ? '构建服务器（单台）'
                : existing
                  ? '部署服务器（可多选）'
                  : '执行服务器（留空则运行时选择）',
              serverIds,
              setServers,
              distribute,
            )}
            {builds && project.repositories.length > 0 && (
              <details>
                <summary>
                  源码 · {project.repositories.find((r) => r.id === repositoryId)?.name ?? '不检出'}
                  {repositoryId && ' · ' + (ref?.value ?? '默认分支')}
                </summary>
                <div className="graph-field-pair">
                  <Field label="项目仓库">
                    <select
                      value={repositoryId}
                      onChange={(e) => {
                        setRepo(e.target.value);
                        setDirectory('');
                        setRef(undefined);
                      }}
                    >
                      <option value="">不检出源码</option>
                      {project.repositories.map((r) => (
                        <option key={r.id} value={r.id}>
                          {r.name}
                        </option>
                      ))}
                    </select>
                  </Field>
                  {repositoryId && (
                    <GraphFieldValue
                      project={project}
                      field={{
                        id: 'template-ref',
                        name: 'Git 版本',
                        type: 'GIT_REF',
                        required: false,
                      }}
                      scope={{ repositoryId }}
                      useRepositoryDefault
                      value={ref}
                      change={(v) => setRef(v as SimplifiedGitRef | undefined)}
                    />
                  )}
                </div>
              </details>
            )}
            {(history || distribute || existing || available.length > 0) && (
              <Artifacts
                label={
                  history
                    ? '历史产物（启动时选择版本）'
                    : existing
                      ? '上游产物'
                      : distribute
                        ? '构建并分发的产物'
                        : '登记产物（可选）'
                }
                options={available}
                ids={artifactIds}
                change={(ids) => {
                  setArtifacts(ids);
                  setFile('');
                  setRoutes(
                    routes.map((r) => ({ ...r, ids: r.ids.filter((v) => ids.includes(v)) })),
                  );
                }}
              />
            )}
            {builds && (
              <>
                <Field
                  label="构建工作目录（可选）"
                  hint="相对工作区根目录。留空时使用首仓目录，无源码时使用工作区。"
                >
                  <input
                    maxLength={300}
                    value={directory}
                    placeholder={repositoryId ? '首仓检出目录' : '.'}
                    onChange={(e) => setDirectory(e.target.value)}
                  />
                </Field>
                {!parallel && image.length === 1 && (
                  <Field label="Dockerfile 路径" hint="相对首仓目录。留空时请用构建命令生成镜像。">
                    <input
                      value={dockerfilePath}
                      placeholder="Dockerfile"
                      onChange={(e) => setFile(e.target.value)}
                    />
                  </Field>
                )}
                <Field
                  label={parallel ? '前端构建命令' : '构建命令'}
                  required={!dockerfilePath}
                  hint={
                    directory.trim()
                      ? '在工作区下的 ' + directory.trim() + ' 执行。'
                      : repositoryId
                        ? '在首仓检出目录内执行。'
                        : '在工作区内执行。'
                  }
                >
                  <textarea
                    rows={3}
                    required={!dockerfilePath}
                    value={buildCommand}
                    onChange={(e) => setBuild(e.target.value)}
                  />
                </Field>
                {parallel && (
                  <>
                    <Field label="后端构建命令" required>
                      <textarea
                        required
                        rows={3}
                        value={otherCommand}
                        onChange={(e) => setOther(e.target.value)}
                      />
                    </Field>
                    <Field
                      label="汇合检查命令"
                      required
                      hint="各分支全部完成后在工作区执行。检查失败将阻止部署。"
                    >
                      <textarea
                        required
                        rows={2}
                        value={check}
                        onChange={(e) => setCheck(e.target.value)}
                      />
                    </Field>
                  </>
                )}
              </>
            )}
            {deploys && (
              <>
                {service(serviceId, setService)}
                <Field
                  label="部署命令"
                  required
                  hint="通过上方列出的环境变量引用产物。请勿粘贴凭据。"
                >
                  <textarea
                    required
                    rows={3}
                    value={deployCommand}
                    onChange={(e) => setDeploy(e.target.value)}
                  />
                </Field>
                {verifyField(verification, setVerification)}
              </>
            )}
            {distribute &&
              routes.map((route, i) => (
                <fieldset className="graph-field-card graph-fields" key={i}>
                  <legend>成功后部署 · 第 {i + 1} 路</legend>
                  <div className="graph-field-pair">
                    <Field label="下游名称" required>
                      <input
                        required
                        maxLength={100}
                        value={route.name}
                        onChange={(e) => patchRoute(i, { name: e.target.value })}
                      />
                    </Field>
                    {service(route.serviceId, (serviceId) => patchRoute(i, { serviceId }))}
                  </div>
                  {servers('部署服务器（可多选）', route.serverIds, (serverIds) =>
                    patchRoute(i, { serverIds }),
                  )}
                  {split && (
                    <Artifacts
                      label="接收上游产物"
                      options={selected}
                      ids={route.ids}
                      change={(ids) => patchRoute(i, { ids })}
                    />
                  )}
                  <Field
                    label="部署命令"
                    required
                    hint="使用本次成功构建的产物变量。跨机部署不能直接访问构建机工作区。"
                  >
                    <textarea
                      required
                      rows={3}
                      value={route.command}
                      onChange={(e) => patchRoute(i, { command: e.target.value })}
                    />
                  </Field>
                  {verifyField(route.verification, (v) => patchRoute(i, { verification: v }))}
                  {routes.length > 2 && (
                    <button
                      type="button"
                      className="button secondary small"
                      onClick={() => setRoutes(routes.filter((_, j) => j !== i))}
                    >
                      移除此路
                    </button>
                  )}
                </fieldset>
              ))}
            {split && routes.length < 6 && (
              <button
                type="button"
                className="button secondary"
                onClick={() => setRoutes([...routes, deployment(routes.length + 1)])}
              >
                再加一路部署
              </button>
            )}
          </fieldset>
        ) : (
          <div className="graph-fields flow-template-preview">
            <strong>
              即将追加 {preview.canvas.endpoints.length} 个入口 · {preview.triggers?.length ?? 0}{' '}
              条暂停规则
            </strong>
            <p>
              系统内置 · {template.name} · {id} · 新增 {preview.canvas.nodes.length} 个节点
            </p>
            <p className="field-note">
              仅追加到草稿，现有节点和规则保持不变。保存后可继续编排，发布和启用规则需另行确认。
            </p>
            {preview.targetReview?.map(
              (r) =>
                (r.protected || r.automaticGrantRequired) && (
                  <div key={r.serverId} role="status">
                    <strong>{selectedName(r.serverId)}</strong>
                    {r.protected ? (
                      <p>
                        目标受生产保护。请在发布后关联入口，通过发布环境单独申请审批，自动触发不能直接写入。
                      </p>
                    ) : (
                      <p>
                        尚未授权自动执行。管理员须复核服务器身份和自动执行授权，新增规则保持暂停。
                      </p>
                    )}
                  </div>
                ),
            )}
            {preview.canvas.endpoints.map(({ startId, endId }) => {
              const start = preview.canvas.nodes.find((n) => n.id === startId);
              const config = start?.start;
              const outputs = preview.canvas.nodes.find((n) => n.id === endId)?.finish?.artifacts;
              const rule = preview.triggers?.find((r) => r.flowId === startId);
              const source =
                rule &&
                [...preview.canvas.nodes, ...canvas.nodes].find(
                  (n) => n.id === rule.upstreamFlowId,
                );
              const reachable = new Set([startId]);
              for (const from of reachable)
                for (const edge of preview.canvas.edges)
                  if (edge.from === from) reachable.add(edge.to);
              return (
                <div key={startId} className="graph-field-card">
                  <strong>
                    {start?.name} ·{' '}
                    {config?.execution?.serverIds?.map(selectedName).join('、') ||
                      '运行时选择服务器'}
                  </strong>
                  <p>
                    新增节点 ·{' '}
                    {preview.canvas.nodes
                      .filter((n) => reachable.has(n.id) || n.id === endId)
                      .map((n) => n.name)
                      .join('、')}
                  </p>
                  {!config?.execution?.serverIds?.length && (
                    <p className="field-note">运行时选择服务器，届时重新核对目标授权和保护范围。</p>
                  )}
                  {source && (
                    <p>
                      {source.name} 成功 → {start?.name}（暂停）
                    </p>
                  )}
                  {config?.release?.serviceId && (
                    <p>
                      服务 ·{' '}
                      {project.services.find((s) => s.id === config.release?.serviceId)?.name}
                    </p>
                  )}
                  {config?.sources?.map((s) => (
                    <p key={s.id}>
                      源码 · {project.repositories.find((r) => r.id === s.repositoryId)?.name} ·{' '}
                      {s.ref?.value ?? '默认分支'}
                    </p>
                  ))}
                  {config?.artifacts?.map((a) => (
                    <p key={a.artifactDefinitionId}>
                      {simplifiedArtifactSourceLabels[a.source ?? 'RUN_PARAMETER']} →{' '}
                      {label(a.artifactDefinitionId)}
                    </p>
                  ))}
                  {!!outputs?.length && (
                    <p>登记 · {outputs.map((a) => label(a.artifactDefinitionId)).join('、')}</p>
                  )}
                </div>
              );
            })}
            <details>
              <summary>核对步骤和命令</summary>
              {preview.canvas.nodes
                .filter((n) => n.type === 'FUNCTION')
                .map((n) => (
                  <div key={n.id}>
                    <strong>{n.name}</strong>
                    {n.build?.repoPath && <p>构建目录 · {n.build.repoPath}</p>}
                    <pre>
                      {[n.shell?.command, n.build?.buildCommand, n.build?.dockerfilePath]
                        .filter(Boolean)
                        .join('\n')}
                    </pre>
                  </div>
                ))}
            </details>
          </div>
        )}
        {conflict && (
          <div role="status">
            <p>草稿或资源已变化。本次输入已保留，请先核对是否已追加，再重新预览。</p>
            {reloadDraft && !dirty && (
              <button
                type="button"
                className="button secondary"
                disabled={busy}
                onClick={async () => {
                  setBusy(true);
                  try {
                    if (await reloadDraft()) {
                      setConflict(false);
                      setError('');
                      void definitions.reload();
                      void targets.servers.reload();
                    }
                  } catch (err) {
                    setError(message(err));
                  } finally {
                    setBusy(false);
                  }
                }}
              >
                载入最新草稿并保留输入
              </button>
            )}
          </div>
        )}
        <ErrorBanner error={error} />
      </div>
      <div className="modal-footer">
        <button
          type="button"
          className="button secondary"
          disabled={busy}
          onClick={() => {
            if (preview) {
              setPreview(undefined);
              setError('');
            } else back();
          }}
        >
          {preview ? '修改参数' : '返回选择'}
        </button>
        {preview ? (
          <button
            type="button"
            className="button secondary"
            onClick={() => copy(preview)}
            disabled={busy}
          >
            复制为自定义模板
          </button>
        ) : (
          hasAI &&
          !quick && (
            <button
              type="button"
              className="button secondary"
              onClick={ask}
              disabled={busy || needsAdmin}
            >
              让 AI 填写
            </button>
          )
        )}
        <button
          type="submit"
          className="button primary"
          disabled={
            dirty ||
            busy ||
            needsAdmin ||
            conflict ||
            definitions.loading ||
            !!definitions.error ||
            ((existing || distribute || history) && !selected.length) ||
            (existing && !upstream)
          }
        >
          {busy ? '正在核对…' : preview ? '追加并保存草稿' : '预览执行流'}
        </button>
      </div>
    </form>
  );
}
