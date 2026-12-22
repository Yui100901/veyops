import { useNodeImpact } from '../nodes/NodeImpact';
import { ImpactButton } from './MaintenanceImpact';
import { InlineEditor, useInlineEditor } from '../../InlineEditor';
import { useState } from 'react';
import type { FormEvent } from 'react';
import { Pencil, Plus, Users } from 'lucide-react';
import { api, formatTime, message, post, remove, useResource } from '../../api';
import {
  Confirm,
  DeleteIconButton,
  ErrorBanner,
  Field,
  Form,
  Loading,
  RefreshButton,
  Section,
  Status,
} from '../../components';
import type {
  DeploymentSummary,
  Server,
  ServerDeployedService,
  ServerDetail,
  ServerGroup,
  ServerProjectReference,
  ServerReleaseHead,
} from '../../models';
import { workspaceOrigin, type EntryOrigin } from '../../workspace-navigation';
import { ServerPicker } from '../operations/BatchTargets';
import { serverServiceManagementPath } from '../service-monitor/service-monitor-route';
import { MountCapacity } from './MountCapacity';
import { ServerMonitoring } from './ServerMonitoring';
import type { MonitorRow } from './monitoring-data';
import { graphWorkbenchPath } from '../execution-graph/graph-workbench-context';
import { deliveryPath, deliveryTaskPath } from '../delivery/delivery-route';
import { projectResourcePath } from '../projects/project-workspace-route';
import { readServerResourceLocation, serverResourceHref } from './server-resource-route';

export function ServerGroups({
  servers,
  canEdit,
  serversLoading,
}: {
  servers: Server[];
  canEdit: boolean;
  serversLoading: boolean;
}) {
  const groups = useResource<ServerGroup[]>('/server-groups');
  const [editing, setEditing] = useInlineEditor<ServerGroup | 'new'>();
  const [deleting, setDeleting] = useState<ServerGroup>();
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  async function deleteGroup() {
    if (!deleting) return;
    setBusy(true);
    setError('');
    try {
      await remove(`/server-groups/${deleting.id}`);
      setDeleting(undefined);
      await groups.reload();
    } catch (err) {
      setError(message(err));
    } finally {
      setBusy(false);
    }
  }
  return (
    <>
      <div hidden={Boolean(editing)}>
        <Section
          title="服务器分组"
          action={
            <>
              <RefreshButton onClick={groups.reload} />
              {canEdit && (
                <button className="button primary" onClick={() => setEditing('new')}>
                  <Plus size={18} />
                  创建分组
                </button>
              )}
            </>
          }
        >
          <ErrorBanner error={groups.error} retry={groups.reload} />
          {groups.loading ? (
            <Loading />
          ) : !groups.data?.length ? (
            <p className="mini-empty">暂无服务器分组</p>
          ) : (
            <div className="resource-list">
              {groups.data.map((group) => (
                <div key={group.id}>
                  <span className="resource-avatar">
                    <Users size={18} />
                  </span>
                  <div>
                    <a className="text-link" href={serverResourceHref({ groupId: group.id })}>
                      {group.name}
                    </a>
                    {group.description && <small>{group.description}</small>}
                    <div className="tags">
                      {group.serverIds.map((id) => (
                        <a
                          className="tag text-link"
                          key={id}
                          href={serverResourceHref({ serverId: id })}
                        >
                          {servers.find((server) => server.id === id)?.name ?? id}
                        </a>
                      ))}
                    </div>
                  </div>
                  <span className="tag">{group.serverIds.length} 台</span>
                  {canEdit && (
                    <span className="row-actions row-actions-end">
                      <button
                        className="button small icon-button edit-action"
                        aria-label={`编辑分组 ${group.name}`}
                        onClick={() => setEditing(group)}
                      >
                        <Pencil size={15} />
                      </button>
                      <DeleteIconButton
                        label={`删除分组 ${group.name}`}
                        onClick={() => {
                          setError('');
                          setDeleting(group);
                        }}
                      />
                    </span>
                  )}
                </div>
              ))}
            </div>
          )}
        </Section>
      </div>
      {editing && (
        <GroupEditor
          group={editing === 'new' ? undefined : editing}
          servers={servers}
          serversLoading={serversLoading}
          onClose={() => setEditing(undefined)}
          onSave={() => {
            setEditing(undefined);
            void groups.reload();
          }}
        />
      )}
      {deleting && (
        <Confirm
          title="删除服务器分组"
          description={`删除「${deleting.name}」及其成员关联。`}
          onClose={() => !busy && setDeleting(undefined)}
          onConfirm={deleteGroup}
          busy={busy}
          error={error}
          label="删除分组"
          destructive
        />
      )}
    </>
  );
}

export function GroupEditor({
  group,
  servers,
  serversLoading,
  onClose,
  onSave,
}: {
  group?: ServerGroup;
  servers: Server[];
  serversLoading: boolean;
  onClose: () => void;
  onSave: () => void;
}) {
  const impact = useNodeImpact();
  const [selected, setSelected] = useState(group?.serverIds ?? []);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  async function save(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    const form = new FormData(event.currentTarget);
    const body = {
      name: String(form.get('name')).trim(),
      description: String(form.get('description')).trim(),
      serverIds: selected,
      expectedRevision: group?.revision,
    };
    setBusy(true);
    setError('');
    try {
      if (group) {
        if (
          !(await impact.submit(`/server-groups/${group.id}`, {
            method: 'PATCH',
            body: JSON.stringify(body),
          }))
        )
          return;
      } else await post('/server-groups', body);
      onSave();
    } catch (err) {
      setError(message(err));
    } finally {
      setBusy(false);
    }
  }
  return (
    <InlineEditor
      busy={busy}
      title={group ? '编辑服务器分组' : '创建服务器分组'}
      onClose={() => !busy && onClose()}
    >
      {impact.dialog}
      <Form onSubmit={save} busy={busy} error={error} onCancel={onClose}>
        <Field label="名称" required>
          <input name="name" defaultValue={group?.name} maxLength={100} required autoFocus />
        </Field>
        <Field label="说明">
          <textarea
            name="description"
            defaultValue={group?.description}
            maxLength={2000}
            rows={2}
          />
        </Field>
        <h3 className="field-title">分组成员</h3>
        {serversLoading ? (
          <Loading />
        ) : (
          <ServerPicker
            servers={servers}
            selected={selected}
            setSelected={setSelected}
            disabled={busy}
          />
        )}
      </Form>
    </InlineEditor>
  );
}

export function DeploymentHistory({
  rows,
  resolveName,
  origin,
}: {
  rows: DeploymentSummary[];
  resolveName?: (row: DeploymentSummary) => string;
  origin: EntryOrigin;
}) {
  return rows.length ? (
    <div className="table-scroll">
      <table>
        <thead>
          <tr>
            <th>部署</th>
            <th>状态</th>
            <th>健康检查</th>
            <th>时间</th>
          </tr>
        </thead>
        <tbody>
          {rows.map((row) => (
            <tr key={row.id}>
              <td>
                <a
                  className="text-link"
                  href={
                    '#' +
                    (row.projectId
                      ? deliveryPath(row.projectId, 'deployments', {
                          ...origin,
                          serviceId: row.serviceId,
                          serverId: row.serverId,
                          recordId: row.id,
                        })
                      : deliveryTaskPath(row.taskId, 'deployments', origin))
                  }
                >
                  {resolveName?.(row) || '查看记录'}
                </a>
                <small className="cell-sub mono" title={row.releaseVersion}>
                  {row.releaseVersion?.slice(0, 12)}
                </small>
              </td>
              <td>
                <Status value={row.status} />
              </td>
              <td>
                <Status value={row.healthStatus} />
              </td>
              <td>{formatTime(row.finishedAt ?? row.startedAt)}</td>
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  ) : (
    <p className="mini-empty">暂无部署记录</p>
  );
}

function ServerDeployedServices({
  rows = [],
  origin,
}: {
  rows?: ServerDeployedService[];
  origin: EntryOrigin;
}) {
  function releaseLink(row: ServerDeployedService, release: ServerReleaseHead) {
    const scope = { ...origin, serverId: row.serverId, serviceId: row.serviceId };
    return (
      '#' +
      (release.deploymentRecordId
        ? deliveryPath(row.projectId, 'deployments', {
            ...scope,
            recordId: release.deploymentRecordId,
          })
        : deliveryTaskPath(release.releaseTaskId, 'deployments', scope))
    );
  }
  return (
    <section className="workbench-stack">
      <h3 className="field-title">已部署服务</h3>
      {rows.length ? (
        <div className="table-scroll">
          <table>
            <thead>
              <tr>
                <th>项目与服务</th>
                <th>实际目标与发布范围</th>
                <th>当前版本</th>
                <th>最近尝试</th>
              </tr>
            </thead>
            <tbody>
              {rows.map((row) => (
                <tr key={JSON.stringify([row.serviceId, row.serverId, row.scopeKey])}>
                  <td>
                    <a
                      className="text-link"
                      href={
                        '#' +
                        projectResourcePath(row.projectId, {
                          ...origin,
                          resource: 'services',
                          serviceId: row.serviceId,
                        })
                      }
                    >
                      {row.serviceName}
                    </a>
                    <small className="cell-sub">{row.projectName}</small>
                  </td>
                  <td>
                    <a className="text-link" href={serverResourceHref({ serverId: row.serverId })}>
                      {row.serverName ?? row.serverId}
                    </a>
                    <small className="cell-sub">
                      {row.location
                        ? (row.method === 'COMPOSE' ? 'Docker Compose · ' : '文件 · ') +
                          row.location
                        : (row.current.environmentName ?? '交付范围未登记')}
                    </small>
                  </td>
                  <td>
                    <a className="text-link" href={releaseLink(row, row.current)}>
                      {row.current.releaseVersion?.slice(0, 12) || '查看当前版本'}
                    </a>
                    <div className="tags">
                      <Status value={row.current.status} />
                      <Status
                        value={
                          row.current.healthStatus === 'UNKNOWN' && row.current.healthObservedAt
                            ? '健康未知'
                            : (row.current.healthStatus ?? 'NOT_CHECKED')
                        }
                      />
                    </div>
                  </td>
                  <td>
                    <a className="text-link" href={releaseLink(row, row.latestAttempt)}>
                      <Status value={row.latestAttempt.status} />
                    </a>
                    <small className="cell-sub">
                      {formatTime(row.latestAttempt.finishedAt ?? row.latestAttempt.startedAt)}
                    </small>
                    {row.latestAttempt.errorSummary && (
                      <small className="cell-sub">{row.latestAttempt.errorSummary}</small>
                    )}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      ) : (
        <p className="mini-empty">暂无已激活的服务。</p>
      )}
    </section>
  );
}

function ServerProjectReferences({ projects }: { projects?: ServerProjectReference[] }) {
  if (!projects?.length) return <p className="mini-empty">当前没有可查看的项目引用。</p>;
  return (
    <div className="server-project-references">
      {projects.map((project) => (
        <section key={project.id}>
          <a className="text-link" href={'#' + projectResourcePath(project.id)}>
            {project.name}
          </a>
          <ul>
            {project.references?.map((ref, index) => {
              const href = ref.runId
                ? '#' + graphWorkbenchPath(project.id, { run: ref.runId, node: ref.nodeId })
                : ref.taskId
                  ? `#/tasks/${encodeURIComponent(ref.taskId)}`
                  : ref.sourceKind === 'GRAPH' || ref.sourceKind === 'TRIGGER'
                    ? '#' +
                      graphWorkbenchPath(project.id, {
                        pane: ref.state === 'DRAFT' ? 'draft' : 'published',
                        version: ref.version,
                        flow: ref.flowId,
                        node: ref.nodeId,
                        field: ref.fieldId,
                      })
                    : '#' +
                      projectResourcePath(project.id, {
                        resource: ref.serviceId ? 'services' : undefined,
                        serviceId: ref.serviceId,
                      });
              return (
                <li key={`${ref.sourceId}:${index}`}>
                  <a className="text-link" href={href}>
                    {ref.label ||
                      [ref.flowName, ref.nodeName].filter(Boolean).join(' · ') ||
                      '查看项目引用'}
                  </a>
                </li>
              );
            })}
          </ul>
        </section>
      ))}
    </div>
  );
}

export function ServerGroupOverview({
  group,
  servers,
  onClose,
  search,
}: {
  group: ServerGroup;
  servers: Server[];
  onClose: () => void;
  search?: string;
}) {
  const { projectId, returnPath } = readServerResourceLocation(search);
  const origin = workspaceOrigin('servers', new URLSearchParams({ groupId: group.id }).toString());
  return (
    <InlineEditor title={group.name} description={group.description} onClose={onClose} wide>
      <div className="form-body">
        <h3 className="field-title">分组成员</h3>
        {group.serverIds.length ? (
          <div className="tags">
            {group.serverIds.map((id) => (
              <a
                className="tag text-link"
                key={id}
                href={serverResourceHref({ serverId: id, projectId, returnPath })}
              >
                {servers.find((server) => server.id === id)?.name || id}
              </a>
            ))}
          </div>
        ) : (
          <p className="mini-empty">该分组暂无成员。</p>
        )}
        <h3 className="field-title">项目引用</h3>
        <ServerProjectReferences projects={group.projects} />
        <ServerDeployedServices rows={group.deployedServices} origin={origin} />
        <h3 className="field-title">最近部署</h3>
        <DeploymentHistory
          rows={group.recentDeployments ?? []}
          resolveName={(row) => servers.find(({ id }) => row.serverId === id)?.name ?? '查看记录'}
          origin={origin}
        />
      </div>
    </InlineEditor>
  );
}

export function ServerOverview({
  server,
  onClose,
  panel,
  mount,
  onPanelChange,
  canManageCapacity,
  monitorRow,
  canEdit,
  onMonitorChange,
  onAuthorizationChange,
}: {
  server: ServerDetail;
  onClose: () => void;
  panel?: 'metrics' | 'capacity';
  mount?: string;
  onPanelChange: (panel?: 'metrics' | 'capacity', mount?: string) => void;
  canManageCapacity: boolean;
  monitorRow?: MonitorRow;
  canEdit: boolean;
  onMonitorChange: () => void;
  onAuthorizationChange: () => void;
}) {
  const entry = server;
  const origin = workspaceOrigin('servers', new URLSearchParams({ serverId: entry.id }).toString());
  const [authorizationBusy, setAuthorizationBusy] = useState(false);
  const [authorizationError, setAuthorizationError] = useState('');
  async function changeAuthorization() {
    setAuthorizationBusy(true);
    setAuthorizationError('');
    try {
      await api(`/servers/${encodeURIComponent(server.id)}/automatic-execution`, {
        method: 'PATCH',
        body: JSON.stringify({ enabled: !server.automaticExecutionEnabled }),
      });
      onAuthorizationChange();
    } catch (error) {
      setAuthorizationError(message(error));
    } finally {
      setAuthorizationBusy(false);
    }
  }
  return (
    <InlineEditor
      title={server.name}
      description={`${server.username}@${server.host}:${server.port}`}
      onClose={onClose}
      wide
    >
      <div className="form-body">
        <nav className="resource-section-switcher" aria-label="服务器详情">
          {canManageCapacity && <ImpactButton servers={[server]} initial={server.id} />}
          <button type="button" aria-pressed={!panel} onClick={() => onPanelChange()}>
            概览
          </button>
          <button
            type="button"
            aria-pressed={panel === 'metrics'}
            onClick={() => onPanelChange('metrics')}
          >
            资源监控
          </button>
          <button
            type="button"
            aria-pressed={panel === 'capacity'}
            onClick={() => onPanelChange('capacity')}
          >
            磁盘空间
          </button>
          {entry.active !== false && (
            <a
              className="button secondary small"
              href={'#' + serverServiceManagementPath(server.id)}
            >
              服务管理
            </a>
          )}
        </nav>
        {entry.active === false && <p className="field-note">此服务器已停用，历史引用仍可查看。</p>}
        {panel === 'capacity' ? (
          <MountCapacity
            serverId={server.id}
            canManage={canManageCapacity}
            mount={mount}
            showAll={() => onPanelChange('capacity')}
          />
        ) : panel === 'metrics' ? (
          <ServerMonitoring
            canCapture={canManageCapacity}
            id={server.id}
            canEdit={canEdit}
            onChange={onMonitorChange}
            summary={monitorRow}
            onOpenCapacity={(path) => onPanelChange('capacity', path)}
          />
        ) : (
          <>
            <div className="task-meta">
              <Status value={entry.status} />
              <span>{entry.osType || '操作系统待检测'}</span>
              <span>最近检测 {formatTime(entry.lastCheckedAt)}</span>
            </div>
            {entry.description && <p>{entry.description}</p>}
            <section>
              <h3 className="field-title">执行流自动执行</h3>
              <p className="field-note">
                {entry.automaticExecutionEnabled ? '已授权' : '未授权'} · 使用当前 SSH
                身份运行自动构建、脚本与发布。
              </p>
              {canEdit && (
                <button type="button" disabled={authorizationBusy} onClick={changeAuthorization}>
                  {entry.automaticExecutionEnabled ? '撤销自动执行授权' : '授权自动执行'}
                </button>
              )}
              <ErrorBanner error={authorizationError} />
            </section>
            <div className="tags">
              {(entry.groups ?? []).map((group) => (
                <a
                  className="tag text-link"
                  key={group.id}
                  href={serverResourceHref({ groupId: group.id })}
                >
                  {group.name}
                </a>
              ))}
            </div>
            <h3 className="field-title">项目引用</h3>
            <ServerProjectReferences projects={entry.projects} />
            <ServerDeployedServices rows={entry.deployedServices} origin={origin} />
            <h3 className="field-title">连接检测</h3>
            {entry.probeHistory?.length ? (
              <div className="table-scroll">
                <table>
                  <thead>
                    <tr>
                      <th>时间</th>
                      <th>状态</th>
                      <th>系统与资源</th>
                    </tr>
                  </thead>
                  <tbody>
                    {entry.probeHistory.map((probe) => (
                      <tr key={probe.id}>
                        <td>{formatTime(probe.checkedAt)}</td>
                        <td>
                          <Status value={probe.status} />
                        </td>
                        <td>
                          {probe.osType ?? '—'}
                          {probe.metrics && (
                            <small className="cell-sub">
                              负载 {probe.metrics.loadAverage} · 内存可用{' '}
                              {Math.round(probe.metrics.memoryAvailableKb / 1024)} MiB · 磁盘可用{' '}
                              {Math.round(probe.metrics.diskAvailableKb / 1024)} MiB
                            </small>
                          )}
                        </td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              </div>
            ) : (
              <p className="mini-empty">暂无检测记录</p>
            )}
            <h3 className="field-title">最近命令与运维</h3>
            {entry.recentCommands?.length ? (
              <div className="table-scroll">
                <table>
                  <thead>
                    <tr>
                      <th>任务</th>
                      <th>状态</th>
                      <th>退出码</th>
                      <th>时间</th>
                    </tr>
                  </thead>
                  <tbody>
                    {entry.recentCommands.map((command) => (
                      <tr key={command.id}>
                        <td>
                          <a className="text-link" href={`#/tasks/${command.taskId}`}>
                            {command.name}
                          </a>
                        </td>
                        <td>
                          <Status value={command.status} />
                        </td>
                        <td>{command.exitCode ?? '—'}</td>
                        <td>{formatTime(command.finishedAt ?? command.startedAt)}</td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              </div>
            ) : (
              <p className="mini-empty">暂无命令记录</p>
            )}
            <h3 className="field-title">最近部署</h3>
            <DeploymentHistory rows={entry.recentDeployments ?? []} origin={origin} />
          </>
        )}
      </div>
    </InlineEditor>
  );
}
