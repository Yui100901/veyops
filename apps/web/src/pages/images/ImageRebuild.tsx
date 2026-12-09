import { useState } from 'react';
import { ApiError, message, post, useResource } from '../../api';
import { ErrorBanner, Field, Loading, Modal } from '../../components';
import type { Project, ProjectDetail } from '../../models';
import { deliveryPath } from '../delivery/delivery-route';
import { WorkspaceHistoryInput } from '../execution-graph/run/WorkspaceHistoryInput';
import { useProjectArtifactDefinitions } from '../projects/delivery/ArtifactDefinitionPicker';

import type { EnvironmentSetSummary } from '../projects/environments/ProjectEnvironmentSets';
import {
  BuildArgEditor,
  BuildArgList,
  type BuildArg,
  type BuildArgChange,
  type RecordedBuildArg,
} from './ImageBuildArgs';
import './image-workspace.css';

type Origin = {
  projectId?: string;
  artifactId?: string;
  serverId?: string;
  imageId?: string;
  canOperate: boolean;
};
interface Source {
  repositoryId: string;
  commitSha: string;
  path?: string;
}
interface History {
  reference: string;
  oldImageId?: string;
  registryDigest?: string;
  repoDigests?: string[];
  runId?: string;
  platform?: string;
  serverId?: string;
  recipe?: {
    sources: Source[];
    contextPath: string;
    dockerfile: string;
    registryId?: string;
    workspaceArtifactId?: string;
    credentialRefs?: string[];
    buildArgs?: RecordedBuildArg[];
  };
  parent: { artifactId?: string; imageId?: string };
  results: { id: string; reference: string; imageId?: string }[];
}
interface Preview {
  id: string;
  reference: string;
  platform: string;
  engineId: string;
  oldImageId?: string;
  oldDigest?: string;
  sources: Source[];
  context: string;
  dockerfile: string;
  contextSha: string;
  bytes: number;
  expiresAt: number;
  buildArgs: RecordedBuildArg[];
  buildArgChanges: BuildArgChange[];
  buildArgsRecorded: boolean;
}

export function ImageRebuildButton(props: Origin) {
  const [open, setOpen] = useState(false);
  return (
    <>
      <button type="button" className="button secondary small" onClick={() => setOpen(true)}>
        {props.canOperate ? '来源与重建' : '查看重建来源'}
      </button>
      {open && <RebuildDialog {...props} close={() => setOpen(false)} />}
    </>
  );
}

function RebuildDialog(props: Origin & { close: () => void }) {
  const [project, setProject] = useState(props.projectId || '');
  const [busy, setBusy] = useState(false);
  const projects = useResource<Project[]>(props.projectId ? null : '/projects');
  return (
    <Modal title="历史镜像来源与重建" onClose={props.close} busy={busy} wide>
      {!props.projectId && (
        <>
          <Field label="关联项目">
            <select value={project} disabled={busy} onChange={(e) => setProject(e.target.value)}>
              <option value="">选择项目</option>
              {projects.data
                ?.filter((p) => p.status !== 'ARCHIVED')
                .map((p) => (
                  <option key={p.id} value={p.id}>
                    {p.name}
                  </option>
                ))}
            </select>
          </Field>
          <ErrorBanner error={projects.error} retry={projects.reload} />
        </>
      )}
      {project && (
        <OriginDetails key={project} {...props} projectId={project} busy={busy} setBusy={setBusy} />
      )}
    </Modal>
  );
}

function OriginDetails(
  props: Origin & { projectId: string; busy: boolean; setBusy: (busy: boolean) => void },
) {
  const base = '/projects/' + props.projectId;
  const project = useResource<ProjectDetail>(base);
  const history = useResource<History>(
    props.artifactId ? base + '/image-rebuilds/artifacts/' + props.artifactId : null,
  );
  const external = useResource<History['results']>(
    props.serverId && props.imageId
      ? base +
          '/image-rebuilds/servers/' +
          props.serverId +
          '/images/' +
          encodeURIComponent(props.imageId)
      : null,
  );
  const sets = useResource<EnvironmentSetSummary[]>(
    props.canOperate || history.data?.recipe?.buildArgs?.length ? base + '/environment-sets' : null,
  );
  const activeSets = (sets.data ?? []).filter((s) => s.archivedAt == null);
  if (history.error || project.error || external.error)
    return (
      <ErrorBanner
        error={history.error || project.error || external.error}
        retry={history.error ? history.reload : external.error ? external.reload : project.reload}
      />
    );
  if (!project.data || (props.artifactId && !history.data)) return <Loading />;
  const h = history.data;
  const results = h?.results ?? external.data ?? [];
  const link = (id: string) => '#' + deliveryPath(props.projectId, 'artifacts', { recordId: id });
  return (
    <>
      <dl className="image-properties">
        <div>
          <dt>原镜像</dt>
          <dd>
            <code>{h?.reference || props.imageId}</code>
            {h?.oldImageId && <code>{h.oldImageId}</code>}
            {h?.registryDigest && <code>{h.registryDigest}</code>}
            {h?.repoDigests?.map((ref) => (
              <code key={ref}>{ref}</code>
            ))}
          </dd>
        </div>
        {h?.runId && (
          <div>
            <dt>来源构建</dt>
            <dd>
              <a
                className="text-link"
                href={'#' + deliveryPath(props.projectId, 'artifacts', { pipelineRunId: h.runId })}
              >
                {h.runId}
              </a>
            </dd>
          </div>
        )}
        {h?.recipe && (
          <div>
            <dt>历史构建配置</dt>
            <dd>
              上下文 <code>{h.recipe.contextPath}</code> · Dockerfile{' '}
              <code>{h.recipe.dockerfile}</code>
              {h.platform && ' · ' + h.platform}
              {h.recipe.registryId && ' · Registry ' + h.recipe.registryId}
              {!!h.recipe.credentialRefs?.length &&
                ' · 凭据引用 ' + h.recipe.credentialRefs.join('、')}
            </dd>
          </div>
        )}
        <div>
          <dt>历史外部参数</dt>
          <dd>
            {h?.recipe?.buildArgs === undefined ? (
              '没有历史参数清单'
            ) : h.recipe.buildArgs.length ? (
              <BuildArgList args={h.recipe.buildArgs} sets={activeSets} />
            ) : (
              '已登记，仅使用 Dockerfile 默认值'
            )}
          </dd>
        </div>
        {h?.recipe?.sources.map((s) => (
          <div key={s.repositoryId + ':' + s.path}>
            <dt>
              {project.data?.repositories.find((r) => r.id === s.repositoryId)?.name ||
                s.repositoryId}
            </dt>
            <dd>
              <code>{s.commitSha}</code> · {s.path || '.'}
            </dd>
          </div>
        ))}
        {(h?.parent?.imageId || h?.parent?.artifactId) && (
          <div>
            <dt>重建自</dt>
            <dd>
              {h.parent.artifactId ? (
                <a href={link(h.parent.artifactId)}>{h.parent.imageId || h.parent.artifactId}</a>
              ) : (
                <code>{h.parent.imageId}</code>
              )}
            </dd>
          </div>
        )}
        {!!results.length && (
          <div>
            <dt>已登记的重建结果</dt>
            <dd>
              {results.map((r) => (
                <a className="text-link" key={r.id} href={link(r.id)}>
                  {r.reference} · {r.imageId || r.id}
                </a>
              ))}
            </dd>
          </div>
        )}
      </dl>
      {props.canOperate && !project.data.archived && (
        <RebuildForm
          {...props}
          history={h}
          project={project.data}
          sets={activeSets}
          setsError={sets.error}
        />
      )}
    </>
  );
}

function RebuildForm({
  project,
  artifactId,
  serverId,
  imageId,
  history,
  sets,
  setsError,
  busy,
  setBusy,
}: Origin & {
  project: ProjectDetail;
  history?: History;
  sets: EnvironmentSetSummary[];
  setsError: string;
  busy: boolean;
  setBusy: (busy: boolean) => void;
}) {
  const recipe = history?.recipe;
  const [mode, setMode] = useState<'GIT' | 'WORKSPACE'>(
    recipe?.workspaceArtifactId ? 'WORKSPACE' : 'GIT',
  );
  const [workspace, setWorkspace] = useState(recipe?.workspaceArtifactId || '');
  const [override, setOverride] = useState(false);
  const [repository, setRepository] = useState(recipe?.sources[0]?.repositoryId || '');
  const [revision, setRevision] = useState('');
  const [kind, setKind] = useState('COMMIT');
  const [context, setContext] = useState(recipe?.contextPath || '.');
  const [file, setFile] = useState(recipe?.dockerfile || 'Dockerfile');
  const [definition, setDefinition] = useState('');
  const [preview, setPreview] = useState<Preview>();
  const [argDraft, setArgDraft] = useState<BuildArg[]>();
  const [acceptedChanges, setAcceptedChanges] = useState(false);
  const args = argDraft ?? recipe?.buildArgs ?? [];
  const [task, setTask] = useState('');
  const [error, setError] = useState('');
  const definitions = useProjectArtifactDefinitions(project.id, !artifactId);
  const manual = !recipe?.sources.length;
  const changeRef = mode === 'GIT' && (manual || override);
  const base = '/projects/' + project.id + '/image-rebuilds';
  function reset() {
    setPreview(undefined);
    setAcceptedChanges(false);
    setError('');
  }
  async function submit(confirm: boolean) {
    setBusy(true);
    setError('');
    if (!confirm) reset();
    try {
      if (confirm && preview) {
        const result = await post<{ taskId: string }>(
          base + '/' + preview.id + '/execute',
          preview.buildArgChanges.length ? { acceptBuildArgChanges: acceptedChanges } : {},
        );
        setTask(result.taskId);
      } else
        setPreview(
          await post<Preview>(base + '/preview', {
            artifactId,
            serverId,
            imageId,
            definitionId: definition || undefined,
            mode,
            workspaceId: mode === 'WORKSPACE' ? workspace : undefined,
            repositoryId: changeRef ? repository : undefined,
            revision: changeRef ? revision : undefined,
            revisionType: changeRef ? kind : undefined,
            contextPath: context,
            dockerfile: file,
            buildArgs: argDraft?.map(({ name, environmentSetId, key }) => ({
              name,
              environmentSetId,
              key,
            })),
          }),
        );
    } catch (e) {
      if (confirm && e instanceof ApiError && e.status === 409) reset();
      setError(message(e));
    } finally {
      setBusy(false);
    }
  }
  if (task)
    return (
      <p role="status">
        已创建重建任务。{' '}
        <a className="text-link" href={'#/tasks/' + task}>
          查看构建日志
        </a>{' '}
        ·{' '}
        <a
          className="text-link"
          href={'#' + deliveryPath(project.id, 'artifacts', { taskId: task })}
        >
          查看新产物与部署入口
        </a>
      </p>
    );
  return (
    <form
      onSubmit={(e) => {
        e.preventDefault();
        void submit(false);
      }}
    >
      <fieldset onChange={reset} disabled={busy} className="form-grid">
        {!artifactId && (
          <Field label="登记到镜像产物">
            <select required value={definition} onChange={(e) => setDefinition(e.target.value)}>
              <option value="">选择项目镜像产物</option>
              {definitions.data
                ?.filter((d) => d.kind === 'DOCKER_IMAGE')
                .map((d) => (
                  <option value={d.id} key={d.id}>
                    {d.name}
                  </option>
                ))}
            </select>
          </Field>
        )}
        <Field label="上下文来源">
          <select value={mode} onChange={(e) => setMode(e.target.value as typeof mode)}>
            <option value="GIT">从固定 Git 提交检出</option>
            <option value="WORKSPACE">使用保留的历史工作区</option>
          </select>
        </Field>
        {mode === 'WORKSPACE' ? (
          <WorkspaceHistoryInput
            projectId={project.id}
            projectName={project.name}
            value={workspace}
            change={(id) => {
              reset();
              setWorkspace(id || '');
            }}
          />
        ) : (
          <>
            {manual ? (
              <p className="field-note">
                缺少可复用的构建来源，请关联仓库与版本，或选择历史工作区。
              </p>
            ) : (
              <label>
                <input
                  type="checkbox"
                  checked={override}
                  onChange={(e) => setOverride(e.target.checked)}
                />{' '}
                指定其他源码版本
              </label>
            )}
            {changeRef && (
              <>
                <Field label="源码仓库">
                  <select
                    required
                    value={repository}
                    onChange={(e) => setRepository(e.target.value)}
                  >
                    <option value="">选择仓库</option>
                    {project.repositories
                      .filter((r) => manual || recipe?.sources.some((s) => s.repositoryId === r.id))
                      .map((r) => (
                        <option value={r.id} key={r.id}>
                          {r.name}
                        </option>
                      ))}
                  </select>
                </Field>
                <Field label="版本类型">
                  <select value={kind} onChange={(e) => setKind(e.target.value)}>
                    <option value="COMMIT">完整提交 SHA</option>
                    <option value="BRANCH">分支</option>
                    <option value="TAG">Tag</option>
                  </select>
                </Field>
                <Field label="Git 版本">
                  <input required value={revision} onChange={(e) => setRevision(e.target.value)} />
                </Field>
              </>
            )}
          </>
        )}
        <Field label="相对上下文目录">
          <input required value={context} onChange={(e) => setContext(e.target.value)} />
        </Field>
        <Field label="上下文内的 Dockerfile">
          <input required value={file} onChange={(e) => setFile(e.target.value)} />
        </Field>
        <BuildArgEditor
          projectId={project.id}
          args={args}
          sets={sets}
          setsError={setsError}
          change={(next) => {
            reset();
            setArgDraft(next);
          }}
        />
      </fieldset>
      <ErrorBanner error={error || definitions.error} />
      {preview && (
        <dl className="image-properties" aria-label="重建预览">
          <div>
            <dt>新标签</dt>
            <dd>
              <code>{preview.reference}</code>
            </dd>
          </div>
          {preview.sources.map((s) => (
            <div key={s.repositoryId + ':' + s.path}>
              <dt>本次提交 · {s.path || '.'}</dt>
              <dd>
                <code>{s.commitSha}</code>
              </dd>
            </div>
          ))}
          <div>
            <dt>构建引擎 / 平台</dt>
            <dd>
              {history?.serverId || serverId || '管理端'} · {preview.engineId} · {preview.platform}
            </dd>
          </div>
          <div>
            <dt>本次外部参数</dt>
            <dd>
              {preview.buildArgs.length ? (
                <BuildArgList args={preview.buildArgs} sets={sets} />
              ) : (
                '使用 Dockerfile 默认值'
              )}
            </dd>
          </div>
          <div>
            <dt>已核验上下文</dt>
            <dd>
              {preview.context} · {preview.dockerfile} · {preview.bytes.toLocaleString()} 字节{' '}
              <code>{preview.contextSha}</code>
            </dd>
          </div>
        </dl>
      )}
      {!!preview?.buildArgChanges.length && (
        <label className="checkbox-row">
          <input
            type="checkbox"
            checked={acceptedChanges}
            disabled={busy}
            onChange={(event) => setAcceptedChanges(event.target.checked)}
          />
          <span>
            确认本次构建参数变更 ·{' '}
            {preview.buildArgChanges
              .map(
                (arg) =>
                  ({ ADDED: '新增', CHANGED: '更新', REMOVED: '移除' })[arg.kind] + ' ' + arg.name,
              )
              .join('、')}
          </span>
        </label>
      )}
      <p className="field-note">
        浮动基础镜像和构建时下载的依赖可能变化。重建生成独立标签；部署需在新产物上单独发起。
      </p>
      <div className="row-actions">
        <button className="button secondary" disabled={busy} type="submit">
          {busy ? '处理中…' : '检查并预览'}
        </button>
        {preview && (
          <button
            className="button primary"
            disabled={busy || (preview.buildArgChanges.length > 0 && !acceptedChanges)}
            type="button"
            onClick={() => void submit(true)}
          >
            确认重建
          </button>
        )}
      </div>
    </form>
  );
}
