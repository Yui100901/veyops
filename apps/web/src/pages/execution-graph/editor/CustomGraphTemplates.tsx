import { useRef, useState } from 'react';
import { useModule } from '../../../modules';
import { askForTemplate } from '../../ai/agent-template';
import { api, ApiError, message, post, remove, useResource } from '../../../api';
import { Confirm, ErrorBanner, Field, Loading } from '../../../components';
import type { Project, ProjectDetail } from '../../../models';
import { graphKey, type GraphCanvas, type GraphFlowExpansion } from '../execution-graph-definition';
import { pathHighlight } from './execution-graph-draft-impact';
import { ProjectGraphEditor } from './ExecutionGraphEditor';
import type { TriggerConfig, TriggerRule } from './graph-trigger-model';
import './custom-graph-templates.css';

type Summary = {
  id: string;
  name: string;
  description: string;
  revision: string;
  entryCount: number;
};
type Draft = Omit<Summary, 'revision' | 'entryCount'> & {
  revision?: string;
  canvas: GraphCanvas;
  triggers: TriggerConfig[];
};
type Preview = {
  parameters: {
    id: string;
    kind: string;
    label: string;
    artifactKind?: string;
    default?: string;
  }[];
  options: Record<string, { id: string; name: string; kind?: string }[]>;
  problems: string[];
  canvas?: GraphCanvas;
  triggers?: TriggerConfig[];
  previewKey?: string;
};
type UseState = {
  item: Summary;
  requestId: string;
  preview: Preview;
  bindings: Record<string, string>;
};
type Props = {
  path: string;
  project: ProjectDetail;
  revision: number;
  dirty: boolean;
  canvas: GraphCanvas;
  close: () => void;
  applied: (startId?: string) => void;
  seed?: GraphFlowExpansion & { triggers?: TriggerConfig[] };
  setBusy: (value: boolean) => void;
};

function newID() {
  // LAN deployments over HTTP have getRandomValues but may lack randomUUID.
  const bytes = crypto.getRandomValues(new Uint8Array(16));
  bytes[6] = (bytes[6]! & 15) | 64;
  bytes[8] = (bytes[8]! & 63) | 128;
  return Array.from(
    bytes,
    (v, i) => ([4, 6, 8, 10].includes(i) ? '-' : '') + v.toString(16).padStart(2, '0'),
  ).join('');
}

function subset(canvas: GraphCanvas, selected: string[]) {
  const nodes = new Set<string>();
  const edges = new Set<number>();
  for (const start of selected) {
    const path = pathHighlight(canvas, start);
    if (!path) throw new Error('选中的入口还没有连通结束节点，请先补全路径。');
    path.nodes.forEach((id) => nodes.add(id));
    path.edges.forEach((i) => edges.add(i));
  }
  return {
    model: canvas.model,
    nodes: canvas.nodes.filter((n) => nodes.has(n.id)),
    edges: canvas.edges.filter((_, i) => edges.has(i)),
    templates: [],
    endpoints: canvas.endpoints.filter((p) => selected.includes(p.startId)),
  };
}

// Keep secrets out of the template editor, network request and local defaults.
// The server independently applies the same restrictions to untrusted clients.
function detached(canvas: GraphCanvas, triggers: TriggerConfig[]) {
  const copy = structuredClone(canvas);
  for (const { start } of copy.nodes) {
    for (const v of [...(start?.variables ?? []), ...(start?.environmentEntries ?? [])]) {
      if (!('key' in v)) continue;
      if (v.value !== undefined && !v.credentialId) v.value = '';
      else delete v.value;
      delete v.credentialId;
    }
  }
  const rules = triggers.map((rule): TriggerConfig => {
    const {
      name,
      kind,
      flowId,
      sourceId,
      repositoryId,
      ref,
      refPrefix,
      tagPattern,
      pushFilter,
      cron,
      timeZone,
      cronMode,
      buildOnFirstObservation,
      webhookProtocol,
      upstreamFlowId,
      upstreamStatus,
    } = rule;
    if (rule.inputValue != null || Object.keys(rule.parameterMappings ?? {}).length)
      throw new Error(
        '所选规则「' + name + '」含触发参数或映射。请先在模板选择中取消该规则，采用后再单独配置。',
      );
    return {
      name,
      kind,
      flowId,
      enabled: false,
      sourceId,
      repositoryId,
      ref,
      refPrefix,
      tagPattern,
      pushFilter,
      cron,
      timeZone,
      cronMode,
      buildOnFirstObservation,
      webhookProtocol,
      upstreamFlowId,
      upstreamStatus,
    };
  });
  return { canvas: copy, triggers: rules };
}

function newDraft(
  canvas: GraphCanvas = { model: 'FLOW_V2', nodes: [], edges: [], endpoints: [], templates: [] },
  triggers: TriggerConfig[] = [],
): Draft {
  return { id: newID(), name: '', description: '', ...detached(canvas, triggers) };
}

function entryName(canvas: GraphCanvas, id?: string | null) {
  return canvas.nodes.find((node) => node.id === id)?.name ?? '使用时绑定外部上游';
}

function TemplateDependencies({
  value,
  onChange,
}: {
  value: Draft;
  onChange: (rules: TriggerConfig[]) => void;
}) {
  const { canvas, triggers } = value;
  function update(index: number, next: Partial<TriggerConfig>) {
    onChange(triggers.map((rule, i) => (index === i ? { ...rule, ...next } : rule)));
  }
  return (
    <fieldset className="graph-fields workbench-stack">
      <legend>触发依赖 · 采用后全部暂停</legend>
      {triggers.map((rule, index) => {
        const external = !canvas.endpoints.some((e) => e.startId === rule.upstreamFlowId);
        return (
          <div key={index} className="graph-field-card workbench-stack">
            <Field label="规则名称">
              <input
                value={rule.name}
                maxLength={100}
                onChange={(e) => update(index, { name: e.target.value })}
              />
            </Field>
            {rule.kind === 'UPSTREAM' ? (
              <div className="template-binding-grid">
                <Field label="上游">
                  <select
                    value={rule.upstreamFlowId ?? ''}
                    onChange={(e) => update(index, { upstreamFlowId: e.target.value })}
                  >
                    <option value={external ? (rule.upstreamFlowId ?? '') : graphKey('external')}>
                      使用时绑定外部上游
                    </option>
                    {canvas.endpoints
                      .filter((e) => e.startId !== rule.flowId)
                      .map(({ startId }) => (
                        <option key={startId} value={startId}>
                          {entryName(canvas, startId)}
                        </option>
                      ))}
                  </select>
                </Field>
                <Field label="触发条件">
                  <select
                    value={rule.upstreamStatus ?? 'SUCCESS'}
                    onChange={(e) =>
                      update(index, {
                        upstreamStatus: e.target.value as TriggerConfig['upstreamStatus'],
                      })
                    }
                  >
                    <option value="SUCCESS">成功</option>
                    <option value="FAILED">失败</option>
                    <option value="ANY">任意结果</option>
                  </select>
                </Field>
                <Field label="下游">
                  <select
                    value={rule.flowId}
                    onChange={(e) => update(index, { flowId: e.target.value })}
                  >
                    {!canvas.endpoints.some((p) => p.startId === rule.flowId) && (
                      <option value={rule.flowId}>请选择下游</option>
                    )}
                    {canvas.endpoints
                      .filter((e) => e.startId !== rule.upstreamFlowId)
                      .map(({ startId }) => (
                        <option key={startId} value={startId}>
                          {entryName(canvas, startId)}
                        </option>
                      ))}
                  </select>
                </Field>
              </div>
            ) : (
              <p>
                {rule.kind} · {rule.cron || rule.ref || rule.tagPattern} →{' '}
                {entryName(canvas, rule.flowId)}
              </p>
            )}
            <button
              type="button"
              className="button secondary small"
              onClick={() => onChange(triggers.filter((_, i) => i !== index))}
            >
              移除规则
            </button>
          </div>
        );
      })}
      <div>
        <button
          type="button"
          className="button secondary small"
          disabled={!canvas.endpoints.length}
          onClick={() =>
            onChange([
              ...triggers,
              {
                name: '上游成功后部署',
                kind: 'UPSTREAM',
                flowId: canvas.endpoints.at(-1)!.startId,
                upstreamFlowId:
                  canvas.endpoints.length > 1 ? canvas.endpoints[0]!.startId : graphKey('external'),
                upstreamStatus: 'SUCCESS',
                enabled: false,
              },
            ])
          }
        >
          添加上游依赖
        </button>
      </div>
    </fieldset>
  );
}

export function CustomGraphTemplates({
  path,
  project,
  canvas,
  revision,
  dirty,
  applied,
  seed,
  setBusy,
  close,
}: Props) {
  const hasAI = useModule('ai');
  const base = path + '/custom-templates';
  const [source, setSource] = useState(project.id);
  const query = source === project.id ? '' : '?sourceProjectId=' + encodeURIComponent(source);
  const projects = useResource<Project[]>('/projects');
  const templates = useResource<Summary[]>(base + query);
  const [draft, setDraft] = useState<Draft | undefined>(() =>
    seed ? newDraft(seed.canvas, seed.triggers) : undefined,
  );
  const [selected, setSelected] = useState<string[]>();
  const [excluded, setExcluded] = useState<string[]>([]);
  const rules = useResource<TriggerRule[]>(selected ? path + '/triggers' : null);
  const [use, setUse] = useState<UseState>();
  const [deleting, setDeleting] = useState<Summary>();
  const [error, setError] = useState('');
  const [notice, setNotice] = useState('');
  const busy = useRef(false);

  async function run(work: () => Promise<void>) {
    if (busy.current) return;
    busy.current = true;
    setBusy(true);
    setNotice('');
    setError('');
    try {
      await work();
    } catch (error) {
      setError(message(error));
    } finally {
      busy.current = false;
      setBusy(false);
    }
  }
  function reset() {
    setSelected(undefined);
    setExcluded([]);
    setDraft(undefined);
    setUse(undefined);
    setError('');
    setNotice('');
  }
  function save(copy: boolean) {
    if (!draft) return;
    const id = copy ? newID() : draft.id;
    void run(async () => {
      const saved = await api<Draft>(base + '/' + id, {
        method: 'PUT',
        body: JSON.stringify({
          name: draft.name,
          description: draft.description,
          expectedRevision: copy ? undefined : draft.revision,
          ...detached(draft.canvas, draft.triggers),
        }),
      });
      reset();
      setSource(project.id);
      setNotice('已保存模板「' + saved.name + '」。项目草稿未修改。');
      if (!query) await templates.reload();
    });
  }
  function startUse(item: Summary) {
    void run(async () => {
      const requestId = newID();
      const preview = await post<Preview>(base + '/' + item.id + '/preview' + query, {
        templateRevision: item.revision,
        expectedRevision: revision,
        requestId,
        bindings: {},
      });
      const bindings = Object.fromEntries(
        preview.parameters
          .filter((p) => p.default != null && p.kind !== 'PLAIN')
          .map((p) => [p.id, p.default!]),
      );
      setUse({ item, preview: { ...preview, problems: [] }, bindings, requestId });
    });
  }
  function apply(confirm: boolean) {
    if (!use || dirty) return;
    void run(async () => {
      const body = {
        templateRevision: use.item.revision,
        expectedRevision: revision,
        requestId: use.requestId,
        bindings: use.bindings,
        previewKey: use.preview.previewKey,
      };
      const url = base + '/' + use.item.id;
      if (!confirm) {
        setUse({ ...use, preview: await post<Preview>(url + '/preview' + query, body) });
        return;
      }
      try {
        const result = await post<{ startId: string }>(url + '/apply' + query, body);
        applied(result.startId);
      } catch (err) {
        if (err instanceof ApiError && [400, 403, 409].includes(err.status)) {
          setUse({ ...use, preview: { ...use.preview, canvas: undefined, previewKey: undefined } });
        }
        throw err;
      }
    });
  }
  return (
    <div className="custom-templates">
      <ErrorBanner error={error} />
      {notice && (
        <p role="status" className="field-note">
          {notice}
        </p>
      )}
      <fieldset className="form-body custom-template-body" disabled={busy.current}>
        {draft ? (
          <div className="workbench-stack">
            <div className="template-binding-grid">
              <Field label="模板名称">
                <input
                  value={draft.name}
                  maxLength={100}
                  onChange={(e) => setDraft({ ...draft, name: e.target.value })}
                />
              </Field>
              <Field label="说明">
                <input
                  value={draft.description}
                  maxLength={500}
                  onChange={(e) => setDraft({ ...draft, description: e.target.value })}
                />
              </Field>
            </div>
            <p className="field-note">
              在独立画布上编辑。仓库与分支、服务、产物、服务器和变量集合在使用时可重新选择。变量值与凭据不会复制，请勿在命令中写入密钥。
            </p>
            <div className="template-canvas">
              <ProjectGraphEditor
                project={project}
                canEdit
                canvas={draft.canvas}
                templateRules={draft.triggers}
                onChange={(next) =>
                  setDraft((prev) =>
                    prev
                      ? { ...prev, canvas: typeof next === 'function' ? next(prev.canvas) : next }
                      : prev,
                  )
                }
              />
            </div>
            <TemplateDependencies
              value={draft}
              onChange={(triggers) => setDraft({ ...draft, triggers })}
            />
            <div className="heading-actions">
              <button type="button" className="button secondary" onClick={reset}>
                取消编辑
              </button>
              {draft.revision && (
                <button
                  type="button"
                  className="button secondary"
                  disabled={!draft.name.trim()}
                  onClick={() => save(true)}
                >
                  另存副本
                </button>
              )}
              <button
                type="button"
                className="button primary"
                disabled={!draft.name.trim()}
                onClick={() => save(false)}
              >
                保存模板
              </button>
            </div>
          </div>
        ) : selected ? (
          <div className="workbench-stack">
            <fieldset className="graph-fields workbench-stack">
              <legend>选择一条或多条执行链</legend>
              {canvas.endpoints.map(({ startId }) => (
                <label className="checkbox-row" key={startId}>
                  <input
                    type="checkbox"
                    checked={selected.includes(startId)}
                    onChange={(e) =>
                      setSelected(
                        e.target.checked
                          ? [...selected, startId]
                          : selected.filter((id) => id !== startId),
                      )
                    }
                  />
                  {entryName(canvas, startId)}
                </label>
              ))}
            </fieldset>
            {rules.loading && <Loading />}
            <ErrorBanner error={rules.error} retry={rules.reload} />
            {(rules.data ?? [])
              .filter((r) => selected.includes(r.flowId))
              .map((r) => (
                <label className="checkbox-row" key={r.id}>
                  <input
                    type="checkbox"
                    checked={!excluded.includes(r.id)}
                    onChange={(e) =>
                      setExcluded(
                        e.target.checked
                          ? excluded.filter((id) => id !== r.id)
                          : [...excluded, r.id],
                      )
                    }
                  />
                  {r.name} ·{' '}
                  {r.kind === 'UPSTREAM' && r.upstreamFlowId && !selected.includes(r.upstreamFlowId)
                    ? '使用时重新绑定上游'
                    : r.kind}
                </label>
              ))}
            <p className="field-note">
              仅复制所选路径和勾选的触发依赖。未选中的上游需重新绑定，Webhook 需重新授权。
            </p>
            <div className="heading-actions">
              <button type="button" className="button secondary" onClick={reset}>
                取消
              </button>
              <button
                type="button"
                className="button primary"
                disabled={!selected.length || !rules.data || !!rules.error}
                onClick={() =>
                  void run(async () => {
                    setDraft(
                      newDraft(
                        subset(canvas, selected),
                        rules.data!.filter(
                          (r) => selected.includes(r.flowId) && !excluded.includes(r.id),
                        ),
                      ),
                    );
                    setSelected(undefined);
                  })
                }
              >
                编辑所选执行链
              </button>
            </div>
          </div>
        ) : use ? (
          <div className="workbench-stack">
            <h3>
              {use.item.name} → {project.name}
            </h3>
            <p className="field-note">
              共 {use.item.entryCount}{' '}
              个入口。相同的仓库、分支、变量集合与产物只需选择一次。不同入口的服务器可分别指定。
            </p>
            <div className="template-binding-grid">
              {use.preview.parameters.map((p) => {
                function change(value: string) {
                  setError('');
                  setUse(
                    (prev) =>
                      prev && {
                        ...prev,
                        bindings: { ...prev.bindings, [p.id]: value },
                        preview: {
                          ...prev.preview,
                          canvas: undefined,
                          previewKey: undefined,
                          problems: [],
                        },
                      },
                  );
                }
                return (
                  <Field
                    key={p.id}
                    label={p.label + (p.artifactKind ? ' · ' + p.artifactKind : '')}
                  >
                    {['PLAIN', 'BRANCH'].includes(p.kind) ? (
                      <input
                        value={use.bindings[p.id] ?? ''}
                        placeholder={p.kind === 'PLAIN' ? '请重新填写普通值' : '分支'}
                        onChange={(e) => change(e.target.value)}
                      />
                    ) : (
                      <select
                        value={use.bindings[p.id] ?? ''}
                        onChange={(e) => change(e.target.value)}
                      >
                        <option value="">请选择</option>
                        {(use.preview.options[p.kind] ?? [])
                          .filter((o) => !p.artifactKind || o.kind === p.artifactKind)
                          .map((o) => (
                            <option key={o.id} value={o.id}>
                              {o.name}
                            </option>
                          ))}
                      </select>
                    )}
                  </Field>
                );
              })}
            </div>
            {dirty && <p role="alert">项目草稿尚未保存，请先保存后再使用模板。</p>}
            {use.preview.problems.length > 0 && (
              <p className="field-note">{use.preview.problems.join('；')}</p>
            )}
            {use.preview.canvas && (
              <>
                <p>将追加以下入口，触发器保持暂停。不会发布或执行。</p>
                {use.preview.canvas.endpoints.map(({ startId }) => (
                  <strong key={startId}>{entryName(use.preview.canvas!, startId)}</strong>
                ))}
                {use.preview.triggers?.map((r, i) => (
                  <p key={i}>
                    {r.name} ·{' '}
                    {r.kind === 'UPSTREAM'
                      ? (use.preview.options.UPSTREAM?.find(
                          (option) => option.id === r.upstreamFlowId,
                        )?.name ?? entryName(use.preview.canvas!, r.upstreamFlowId)) +
                        ' · ' +
                        r.upstreamStatus
                      : r.kind}{' '}
                    → {entryName(use.preview.canvas!, r.flowId)}
                  </p>
                ))}
                <div className="template-canvas">
                  <ProjectGraphEditor
                    canvas={use.preview.canvas}
                    project={project}
                    canEdit={false}
                    templateRules={use.preview.triggers ?? []}
                    onChange={() => {}}
                  />
                </div>
              </>
            )}
            <div className="heading-actions">
              <button type="button" className="button secondary" onClick={reset}>
                取消预览
              </button>
              <button
                type="button"
                className="button primary"
                disabled={dirty}
                onClick={() => apply(!!use.preview.previewKey)}
              >
                {use.preview.previewKey ? '确认追加到草稿' : '核对绑定并预览'}
              </button>
            </div>
          </div>
        ) : (
          <>
            <div className="heading-actions">
              <button type="button" className="button primary" onClick={() => setDraft(newDraft())}>
                新建空白模板
              </button>
              <button
                type="button"
                className="button secondary"
                disabled={!canvas.endpoints.length}
                onClick={() => setSelected([])}
              >
                从当前画布另存
              </button>
            </div>
            <Field label="模板所属项目">
              <select
                value={source}
                onChange={(e) => {
                  reset();
                  setSource(e.target.value);
                }}
              >
                <option value={project.id}>{project.name}（当前项目）</option>
                {projects.data
                  ?.filter((p) => p.id !== project.id)
                  .map((p) => (
                    <option key={p.id} value={p.id}>
                      {p.name}
                    </option>
                  ))}
              </select>
            </Field>
            <ErrorBanner
              error={templates.error || projects.error}
              retry={() => {
                void templates.reload();
                void projects.reload();
              }}
            />
            {templates.loading && <Loading />}
            {templates.data?.length === 0 && (
              <p className="field-note">该项目尚无自定义模板。也可以在系统内置模板预览中另存。</p>
            )}
            {templates.data?.map((t) => (
              <div key={t.id} className="graph-field-card workbench-stack">
                <strong>
                  {t.name} · {t.entryCount} 个入口
                </strong>
                {t.description && <p className="field-note">{t.description}</p>}
                <div className="heading-actions">
                  <button
                    type="button"
                    className="button primary small"
                    onClick={() => startUse(t)}
                  >
                    使用模板
                  </button>
                  {!query && (
                    <>
                      {hasAI && (
                        <button
                          type="button"
                          className="button secondary small"
                          onClick={() => {
                            askForTemplate(project.id, 'CUSTOM', { templateName: t.name });
                            close();
                          }}
                        >
                          请 AI 分析填参
                        </button>
                      )}
                      <button
                        type="button"
                        className="button secondary small"
                        onClick={() =>
                          void run(async () => setDraft(await api<Draft>(base + '/' + t.id)))
                        }
                      >
                        编辑
                      </button>
                      <button
                        type="button"
                        className="button secondary small"
                        onClick={() => setDeleting(t)}
                      >
                        删除
                      </button>
                    </>
                  )}
                </div>
              </div>
            ))}
          </>
        )}
      </fieldset>
      {deleting && (
        <Confirm
          destructive
          title={'删除模板「' + deleting.name + '」？'}
          description="删除后无法再用它创建执行链。已生成的草稿、版本、规则和历史记录不受影响。"
          label="删除模板"
          busy={busy.current}
          error={error}
          onClose={() => setDeleting(undefined)}
          onConfirm={() =>
            void run(async () => {
              await remove(base + '/' + deleting.id + '?expectedRevision=' + deleting.revision);
              setDeleting(undefined);
              await templates.reload();
            })
          }
        />
      )}
    </div>
  );
}
