import { lazy, useState } from 'react';
import { api, formatTime, message, navigate, post, useResource } from '../../api';
import { Confirm, ErrorBanner, Field, Loading, Section } from '../../components';
import type { ManagedUser, ProjectDetail, User, WorkspaceOptions } from '../../models';
import { ResourceLink, ResourcePicker, type ResourceItem } from '../../ResourceReferences';
import { ProjectGrants } from '../access/ProjectGrants';
import { ExecutionGraphTriggers } from '../execution-graph/editor/ExecutionGraphTriggers';
import { triggerFlows } from '../execution-graph/editor/graph-trigger-model';
import type { GraphDocument } from '../execution-graph/execution-graph-definition';
import { simplifiedModel } from '../execution-graph/simplified-flow';
import { serviceMonitorPath } from '../service-monitor/service-monitor-route';
import { EnvironmentVariables } from './environments/EnvironmentVariables';
import { projectEntryPath, projectGraphPath, type ProjectScope } from './project-workspace-route';
import '../nodes/nodes.css';

type Props = {
  project: ProjectDetail;
  user: User;
  scope: ProjectScope;
  reload: () => Promise<void>;
};
const ProjectOperations = lazy(() => import('./ProjectOperations'));
const ProjectScenes = lazy(() => import('./ProjectScenes'));
type Panel =
  | 'operations'
  | 'scenes'
  | 'links'
  | 'variables'
  | 'permissions'
  | 'monitors'
  | 'triggers'
  | 'overview';

function Overview({ project, user, scope, reload }: Props) {
  const ws = project.workspace!;
  const [options, choose] = useState<WorkspaceOptions>({ flows: ws.flows, delivery: ws.delivery });
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  const [success, saved] = useState(false);
  const canEdit = !project.archived && user.role !== 'VIEWER';
  const toggles = [
    ['flows', '执行链', '编排流程、发布版本并配置触发器'],
    ['delivery', '交付配置', '管理仓库、环境、服务和产物'],
  ] as const;
  async function update() {
    setBusy(true);
    setError('');
    try {
      await api('/projects/' + project.id + '/workspace', {
        method: 'PUT',
        body: JSON.stringify({ workspace: options, expectedRevision: ws.revision }),
      });
      await reload();
      saved(true);
    } catch (e) {
      setError(message(e));
    } finally {
      setBusy(false);
    }
  }
  return (
    <div className="workbench-stack">
      <Section
        title="项目概览"
        subtitle={
          project.archived
            ? '项目已归档，历史记录仍可查阅。'
            : '资源与权限按项目独立管理。同一资源可由多个项目引用。'
        }
        body="regular"
      >
        <div className="workbench-actions">
          <a
            className="button primary small"
            href={'#' + projectEntryPath(project.id, 'links', scope)}
          >
            查看项目资源
          </a>
          {ws.flows && (
            <a className="button secondary small" href={'#' + projectGraphPath(project.id, scope)}>
              进入执行图
            </a>
          )}
          {canEdit && (
            <a
              className="text-link"
              href={'#' + projectEntryPath(project.id, 'permissions', scope)}
            >
              管理资源授权
            </a>
          )}
        </div>
      </Section>
      <Section
        title="项目功能"
        subtitle="关闭功能保留配置与历史。自动触发暂停后需手动重新启用。"
        body="regular"
      >
        <div className="workbench-stack">
          {toggles.map(([key, name, caption]) => (
            <label className="workspace-option" key={key}>
              <input
                type="checkbox"
                checked={options[key]}
                disabled={!canEdit || busy || !ws.installed[key]}
                onChange={(e) => {
                  saved(false);
                  choose({ ...options, [key]: e.target.checked });
                }}
              />
              <span>
                <strong>{name}</strong>
                <small>{ws.installed[key] ? caption : '当前未安装'}</small>
              </span>
            </label>
          ))}
          <ErrorBanner error={error} />
          {canEdit && (
            <div className="workbench-actions">
              <button
                type="button"
                className="button primary"
                disabled={busy || (ws.flows === options.flows && ws.delivery === options.delivery)}
                onClick={() => void update()}
              >
                保存项目功能
              </button>
              {success && <span role="status">项目功能已保存</span>}
            </div>
          )}
        </div>
      </Section>
    </div>
  );
}

type Link = {
  id: string;
  item: ResourceItem;
  createdBy?: string;
  createdAt: number;
  source: string;
  grants: number;
  otherProjects: number;
};
type Impact = {
  id: string;
  grants: {
    id: string;
    username: string;
    purpose: string;
    capabilityId: string;
    capabilityVersion: number;
  }[];
  otherProjects: number;
  impact: string;
  canUnlink: boolean;
};
function Links({ project, user, scope }: Props) {
  const path = '/projects/' + project.id + '/workspace/resources';
  const resources = useResource<{ items: Link[] }>(path);
  const [error, setError] = useState('');
  const [busy, setBusy] = useState(false);
  const [picked, pick] = useState<ResourceItem>();
  const [preview, show] = useState<Impact>();
  const canEdit = user.role !== 'VIEWER' && !project.archived;
  async function change(task: () => Promise<void>) {
    if (busy) return;
    setBusy(true);
    setError('');
    try {
      await task();
    } catch (e) {
      setError(message(e));
    } finally {
      setBusy(false);
    }
  }
  return (
    <div className="workbench-stack">
      {canEdit && (
        <Section
          title="引用已有资源"
          subtitle="选择后确认引用。读取、订阅与控制须在权限页单独授权。"
          body="regular"
        >
          <ResourcePicker
            onPick={(item) => {
              setError('');
              pick(item);
            }}
          />
        </Section>
      )}
      <Section
        title="项目资源"
        body="regular"
        action={
          canEdit && (
            <a
              className="text-link"
              href={'#' + projectEntryPath(project.id, 'permissions', scope)}
            >
              管理授权
            </a>
          )
        }
      >
        <ErrorBanner error={resources.error} retry={resources.reload} />
        {!picked && !preview && <ErrorBanner error={error} />}
        {resources.loading && <Loading />}
        {resources.data?.items.length === 0 && <p className="mini-empty">尚未引用资源</p>}
        {resources.data?.items.map((r) => (
          <div className="workspace-row" key={r.id}>
            <div>
              <ResourceLink item={r.item} />
              <small>
                {r.source === 'GRANT' ? '来自授权' : '手动引用'} · {r.createdBy || '历史记录'} ·{' '}
                {formatTime(r.createdAt)}
              </small>
            </div>
            <span>
              关联授权 {r.grants} · 其他项目 {r.otherProjects}
            </span>
            {canEdit && (
              <button
                type="button"
                className="button secondary small"
                disabled={busy}
                onClick={() =>
                  void change(async () =>
                    show(await post<Impact>(path + '/' + r.id + '/preview-unlink', {})),
                  )
                }
              >
                解除引用
              </button>
            )}
          </div>
        ))}
      </Section>
      {picked && (
        <Confirm
          title="引用资源"
          description={
            '将「' +
            (picked.name || picked.ref.id) +
            '」加入项目「' +
            project.name +
            '」。已有引用会保留。'
          }
          error={error}
          busy={busy}
          label="确认引用"
          onClose={() => {
            pick(undefined);
            setError('');
          }}
          onConfirm={() =>
            void change(async () => {
              await post(path, { ref: picked.ref });
              pick(undefined);
              await resources.reload();
            })
          }
        />
      )}
      {preview && (
        <Confirm
          title="解除引用的影响"
          description={
            '将撤销本项目 ' +
            preview.grants.length +
            ' 项关联授权。底层资源与其他 ' +
            preview.otherProjects +
            ' 个项目的引用均保留。'
          }
          detail={
            <div className="workbench-stack">
              {preview.grants.map((g) => (
                <div key={g.id}>
                  {g.username} · {g.purpose} · {g.capabilityId} v{g.capabilityVersion}
                </div>
              ))}
              {!preview.canUnlink && <strong>请由管理员解除带有授权的引用。</strong>}
            </div>
          }
          error={error}
          busy={busy}
          destructive={preview.canUnlink}
          label={preview.canUnlink ? '确认解除' : '知道了'}
          onClose={() => {
            show(undefined);
            setError('');
          }}
          onConfirm={() =>
            void change(async () => {
              if (preview.canUnlink)
                await post(path + '/' + preview.id + '/unlink', { expectedImpact: preview.impact });
              show(undefined);
              await resources.reload();
            })
          }
        />
      )}
    </div>
  );
}

function Permissions({ user, project }: Props) {
  const users = useResource<ManagedUser[]>(user.role === 'ADMIN' ? '/users' : null);
  return (
    <>
      <ErrorBanner error={users.error} retry={users.reload} />
      <ProjectGrants projects={[project]} users={users.data} actor={user.id} />
    </>
  );
}

function Monitors({ project }: Props) {
  const rows = useResource<{ id: string; name: string; serviceName?: string }[]>(
    '/projects/' + project.id + '/workspace/monitors',
  );
  return (
    <Section title="关联监控" body="regular">
      <ErrorBanner error={rows.error} retry={rows.reload} />
      {rows.loading && <Loading />}
      {rows.data?.length === 0 && <p className="mini-empty">暂无关联监控</p>}
      {rows.data?.map((r) => (
        <div key={r.id} className="workspace-row">
          <a className="text-link" href={'#' + serviceMonitorPath(r.id)}>
            {r.name}
          </a>
          {r.serviceName}
        </div>
      ))}
    </Section>
  );
}

function Triggers({ project, user, scope }: Props) {
  const path = '/projects/' + project.id + '/execution-graph';
  const graph = useResource<GraphDocument>(path);
  const ver = graph.data?.publishedVersion;
  const pub = useResource<{
    version: number;
    definition: GraphDocument['draft'];
    retiredAt?: number;
  }>(ver ? path + '/versions/' + ver : null);
  const [choice, select] = useState('');
  const flows = pub.data ? triggerFlows(pub.data.definition) : [];
  const active = flows.find((f) => f.id === choice) ?? flows[0];
  const admin = user.role === 'ADMIN' && !project.archived;
  return (
    <Section
      title="入口触发器"
      subtitle="选择已发布入口，检查来源限制并管理触发规则。"
      body="regular"
    >
      <ErrorBanner
        error={graph.error || pub.error}
        retry={graph.error ? graph.reload : pub.reload}
      />
      {graph.loading || (ver && pub.loading) ? (
        <Loading />
      ) : active && pub.data ? (
        <div className="workbench-stack">
          <Field label="已发布入口">
            <select value={active.id} onChange={(e) => select(e.target.value)}>
              {flows.map((f) => (
                <option value={f.id} key={f.id}>
                  {f.name}
                </option>
              ))}
            </select>
          </Field>
          <ExecutionGraphTriggers
            key={active.id}
            path={path}
            project={project}
            startId={active.id}
            latestVersion={pub.data.version}
            flows={flows}
            canManage={
              admin && !pub.data.retiredAt && pub.data.definition.canvas?.model === simplifiedModel
            }
            canPause={admin}
            canInvoke={user.role !== 'VIEWER' && !project.archived}
            manualHref={'#' + projectGraphPath(project.id, { ...scope, start: active.id })}
            onRun={(run) =>
              navigate(projectGraphPath(project.id, { ...scope, run, pane: 'history' }))
            }
          />
        </div>
      ) : (
        !graph.error && !pub.error && <p className="mini-empty">请先在执行图中发布入口。</p>
      )}
    </Section>
  );
}

export default function ProjectWorkspacePanels({ entry, ...props }: Props & { entry: Panel }) {
  switch (entry) {
    case 'operations':
      return <ProjectOperations project={props.project} user={props.user} />;
    case 'scenes':
      return <ProjectScenes project={props.project} user={props.user} />;
    case 'links':
      return <Links {...props} />;
    case 'permissions':
      return <Permissions {...props} />;
    case 'variables':
      return (
        <Section title="项目公共变量" body="regular">
          <EnvironmentVariables projectId={props.project.id} user={props.user} />
        </Section>
      );
    case 'monitors':
      return <Monitors {...props} />;
    case 'triggers':
      return <Triggers {...props} />;
    case 'overview':
      return <Overview {...props} />;
  }
}
