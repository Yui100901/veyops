import {
  RunExecutionEvidence,
  type ExecutionEvidence,
} from '../execution-graph/run/RunExecutionEvidence';
import { useState } from 'react';
import { formatTime, useResource } from '../../api';
import { ErrorBanner, Loading, Modal, RefreshButton, Section, Status } from '../../components';
import { ChoicePageControls, useChoicePage } from '../execution-graph/run/ArtifactChoicePage';
import { ResourceSelect } from '../execution-graph/editor/ExecutionGraphFields';
import type { ResourceCatalog, ResourceScope } from './resource-access';
import { type DeploymentResult, DeploymentOutcome, type Recovery } from './DeploymentOutcome';

type Step = {
  nodeId: string;
  type: string;
  name: string;
  status: string;
  summary?: string;
  startedAt?: number;
  finishedAt?: number;
};
type RecordRow = ExecutionEvidence & {
  id: string;
  projectName: string;
  projectId: string;
  environmentName?: string;
  environmentId?: string;
  flowId: string;
  flowName: string;
  runNumber?: number;
  serverId: string;
  serverName?: string;
  status: string;
  createdAt: number;
  finishedAt?: number;
  durationMs?: number;
  username?: string;
  version: number;
  triggerType: string;
  eventId?: string;
  deliveryId?: string;
  approvalId?: string;
  batch?: boolean;
  attempt?: number;
  sources?: { commitSha: string; ref?: string; triggered?: boolean }[];
  artifacts?: {
    id: string;
    input?: boolean;
    name?: string;
    kind?: string;
    digest?: string;
    fingerprint?: string;
    unavailable?: boolean;
  }[];
  failure?: Step;
  deployment?: DeploymentResult;
  nodes?: Step[];
};
type Workspace = ResourceCatalog & { scope: ResourceScope };
type Reapply = (id: string, recovery?: Recovery) => void;

function RunIdentity({ item }: { item: RecordRow }) {
  return (
    <>
      <strong>
        {item.runNumber ? '#' + item.runNumber + ' · ' : ''}
        {item.flowName} · v{item.version}
      </strong>
      <small className="cell-sub">
        {item.projectName} / {item.environmentName ?? '未标记环境'}
      </small>
      <small className="cell-sub">
        {item.serverName ?? '目标不可用'}
        {item.batch ? ' · 批次成员（第 ' + item.attempt + ' 次）' : ''}
      </small>
    </>
  );
}
function Sources({ item, full = false }: { item: RecordRow; full?: boolean }) {
  return (
    <>
      <div>
        {item.triggerType} · {item.username ?? '系统'}
      </div>
      {item.sources?.map((source, i) => (
        <small key={i} className="cell-sub">
          {source.triggered && '触发来源 · '}
          {source.ref} <code>{full ? source.commitSha : source.commitSha.slice(0, 12)}</code>
        </small>
      ))}
      {item.deliveryId && <small className="cell-sub">投递 · {item.deliveryId}</small>}
      {full && item.eventId && <small className="cell-sub">事件 · {item.eventId}</small>}
    </>
  );
}
function Timing({ item }: { item: RecordRow }) {
  return (
    <>
      <span>{formatTime(item.createdAt)}</span>
      <small className="cell-sub">
        {item.durationMs != null
          ? '耗时 ' + (item.durationMs / 1000).toFixed(2) + ' 秒'
          : item.finishedAt
            ? '耗时未知'
            : '尚未结束'}
      </small>
    </>
  );
}
function Outcome({ item, compact = false }: { item: RecordRow; compact?: boolean }) {
  return (
    <>
      {item.deployment ? (
        <DeploymentOutcome result={item.deployment} compact={compact} />
      ) : (
        <Status value={item.status} />
      )}
      {item.failure && (
        <p className="field-note">
          失败位置 · {item.failure.name}（{item.failure.nodeId}）<br />
          {item.failure.summary}
        </p>
      )}
    </>
  );
}

export function TeamRunDialog({
  id,
  onClose,
  restore,
}: {
  id: string;
  onClose: () => void;
  restore?: Reapply;
}) {
  const detail = useResource<RecordRow>('/access/history/' + encodeURIComponent(id), 15000);
  const item = detail.error ? undefined : detail.data;
  return (
    <Modal wide title="运行详情" description={id} onClose={onClose}>
      <div className="form-body">
        <ErrorBanner error={detail.error} retry={detail.reload} />
        {detail.loading && <Loading />}
        {item && (
          <>
            <div>
              <RunIdentity item={item} />
              <Timing item={item} />
            </div>
            <div>
              <Sources item={item} full />
            </div>
            {item.approvalId && <div>审批单 · {item.approvalId} · 已提交运行</div>}
            <div>
              <Outcome item={item} />
              <RunExecutionEvidence item={item} />
            </div>
            {restore && item.environmentId && item.deployment?.recoverable && (
              <button
                className="button secondary"
                onClick={() => {
                  onClose();
                  restore(item.environmentId!, { flowId: item.flowId, serverId: item.serverId });
                }}
              >
                预览回滚
              </button>
            )}
            <strong>产物版本</strong>
            {item.artifacts?.length ? (
              item.artifacts.map((a, i) => (
                <div key={i} className="access-review">
                  {a.input ? '输入' : '产出'} · {a.name || a.kind || '产物'}{' '}
                  {a.unavailable && <span className="tag">不可用</span>}
                  <small className="cell-sub">{a.id}</small>
                  {a.digest && <small className="cell-sub">摘要 · {a.digest}</small>}
                  {a.fingerprint && <small className="cell-sub">实物指纹 · {a.fingerprint}</small>}
                </div>
              ))
            ) : (
              <small>本次无已登记的产物。</small>
            )}
            <strong>执行节点</strong>
            <small>仅展示安全摘要。排查原始日志时请向管理员提供运行编号。</small>
            {item.nodes?.map((n) => (
              <div key={n.nodeId} className="access-review">
                <Status value={n.status} /> {n.name} · {n.type}
                <small className="cell-sub">
                  {n.nodeId}
                  {n.startedAt ? ' · ' + formatTime(n.startedAt) : ''}
                </small>
                {n.summary && <p>{n.summary}</p>}
              </div>
            ))}
          </>
        )}
      </div>
      <div className="modal-footer">
        <RefreshButton onClick={detail.reload} />
        <button className="button secondary" onClick={onClose}>
          关闭
        </button>
      </div>
    </Modal>
  );
}

export function TeamHistory({
  catalog,
  project,
  restore,
}: {
  catalog: Workspace;
  project?: string;
  restore?: Reapply;
}) {
  const [projectId, setProject] = useState(project ?? '');
  const [environmentId, setEnvironment] = useState('');
  const [flowId, setFlow] = useState('');
  const [serverId, setServer] = useState('');
  const [filter, setFilter] = useState('');
  const [active, setActive] = useState<RecordRow>();
  const environments = catalog.environments.filter(
    (env) => !projectId || env.projectId === projectId,
  );
  const env = environments.find((e) => e.id === environmentId);
  const flows =
    catalog.projects
      .find((p) => p.id === (projectId || env?.projectId))
      ?.flows.filter((f) => !env || env.flowIds.includes(f.id)) ?? [];
  const servers = catalog.servers.filter((s) => !env || env.serverIds.includes(s.id));
  const page = useChoicePage<RecordRow>(
    '/access/history',
    new URLSearchParams({ projectId, environmentId, flowId, serverId, filter }),
  );
  const rows = page.error ? [] : (page.data?.items ?? []);
  const canRestore =
    active?.environmentId &&
    (!catalog.scope.restricted || catalog.scope.runEnvironmentIds.includes(active.environmentId));
  return (
    <Section
      title="运行记录"
      subtitle="展示本人、经本人审批和获准交接的运行。按目标区分部署与业务验证。"
      action={<RefreshButton onClick={page.reload} />}
    >
      <div className="team-history">
        <div className="team-history-filters">
          {!project && (
            <ResourceSelect
              label="项目"
              value={projectId}
              options={catalog.projects}
              empty="全部项目"
              change={(id) => {
                setProject(id ?? '');
                setEnvironment('');
                setFlow('');
                setServer('');
              }}
            />
          )}
          <ResourceSelect
            label="发布环境"
            value={environmentId}
            options={environments}
            empty="全部环境"
            change={(id) => {
              setEnvironment(id ?? '');
              setFlow('');
              setServer('');
            }}
          />
          <ResourceSelect
            label="入口"
            value={flowId}
            disabled={!projectId && !env}
            options={flows}
            empty="全部入口"
            change={(id) => setFlow(id ?? '')}
          />
          <ResourceSelect
            label="目标"
            value={serverId}
            options={servers}
            empty="全部服务器"
            change={(id) => setServer(id ?? '')}
          />
          <ResourceSelect
            label="结果"
            value={filter}
            options={[
              { id: 'FAILED', name: '异常运行' },
              { id: 'PENDING', name: '排队或执行中' },
              { id: 'CURRENT', name: '当前在用' },
              { id: 'VERIFIED', name: '最近验证通过' },
            ]}
            empty="全部记录"
            change={(id) => setFilter(id ?? '')}
          />
        </div>
        <ChoicePageControls page={page} label="查找运行、申请、提交或投递编号" />
        <ErrorBanner error={page.error} retry={page.reload} />
        {page.loading ? (
          <Loading />
        ) : (
          !page.error &&
          (rows.length ? (
            <div className="table-scroll">
              <table>
                <thead>
                  <tr>
                    <th>运行 / 目标</th>
                    <th>来源</th>
                    <th>受理时间</th>
                    <th>结果</th>
                    <th>详情</th>
                  </tr>
                </thead>
                <tbody>
                  {rows.map((item) => (
                    <tr key={item.id}>
                      <td>
                        <RunIdentity item={item} />
                      </td>
                      <td>
                        <Sources item={item} />
                        <small className="cell-sub">{item.artifacts?.length ?? 0} 项产物</small>
                      </td>
                      <td>
                        <Timing item={item} />
                      </td>
                      <td>
                        <Outcome item={item} compact />
                      </td>
                      <td>
                        <button
                          type="button"
                          className="text-button"
                          onClick={() => setActive(item)}
                        >
                          查看运行
                        </button>
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          ) : (
            <p>暂无匹配的运行记录。</p>
          ))
        )}
      </div>
      {active && (
        <TeamRunDialog
          id={active.id}
          restore={canRestore ? restore : undefined}
          onClose={() => setActive(undefined)}
        />
      )}
    </Section>
  );
}

export function ProjectHistory({
  id,
  name,
  onClose,
}: {
  id: string;
  name: string;
  onClose: () => void;
}) {
  const workspace = useResource<Workspace>('/access/workspace');
  return (
    <Modal title={name + ' · 交付历史'} onClose={onClose} wide>
      <div className="form-body">
        {workspace.loading && <Loading />}
        <ErrorBanner error={workspace.error} retry={workspace.reload} />
        {workspace.data && !workspace.error && (
          <TeamHistory project={id} catalog={workspace.data} />
        )}
      </div>
    </Modal>
  );
}
