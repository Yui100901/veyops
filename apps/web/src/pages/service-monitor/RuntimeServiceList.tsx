import { useModule } from '../../modules';
import { RecreationDialog, RecreationHistory } from './ContainerRecreation';
import { ContainerConfigDialog } from './ContainerConfigDialog';
import { MountReportDialog } from './DockerMountInventory';
import { useEffect, useRef, useState } from 'react';
import { Play, RefreshCw, RotateCw, ScrollText, Square } from 'lucide-react';
import { ApiError, formatTime, message, post, refreshResourceLists, useResource } from '../../api';
import {
  Confirm,
  ErrorBanner,
  Field,
  Loading,
  Modal,
  RefreshButton,
  Section,
} from '../../components';
import { monitorStatusNames, monitorStatusTone } from './monitor-activity';
import { runtimeLabels, type RuntimeType } from './monitor-types';
import { RuntimeMonitorControls, type RuntimeAssociation } from './RuntimeMonitorControls';
import { useRuntimeLogTail } from './useRuntimeLogTail';
import { serviceMonitorLogPath } from './service-monitor-route';
import type { ServiceFilters } from './ServiceManagementList';

type RuntimeAction = 'START' | 'STOP' | 'RESTART' | 'REMOVE' | 'RENAME';
const actionNames = {
  START: '启动',
  STOP: '停止',
  RESTART: '重启',
  RENAME: '重命名',
  REMOVE: '删除容器',
};
const operationLabels = {
  PROCESSING: '处理中',
  SUCCEEDED: '命令成功',
  FAILED: '命令失败',
  UNCERTAIN: '结果待核对',
};
interface OperationRecord {
  failure?: string;
  instance_id: string;
  id: string;
  name: string;
  action: RuntimeAction;
  type: RuntimeType;
  status: keyof typeof operationLabels;
  observed: string | null;
  created_at: number;
}
function newRequestId() {
  // getRandomValues is available on HTTP LAN deployments as well.
  const bytes = crypto.getRandomValues(new Uint8Array(16));
  bytes[6] = (bytes[6]! & 15) | 64;
  bytes[8] = (bytes[8]! & 63) | 128;
  return Array.from(
    bytes,
    (b, i) => ([4, 6, 8, 10].includes(i) ? '-' : '') + b.toString(16).padStart(2, '0'),
  ).join('');
}
interface ConfirmedOperation {
  binding?: string;
  newName?: string;
  requestId: string;
  id: string;
  type: RuntimeType;
  action: RuntimeAction;
}
function readConfirmation(base: string): ConfirmedOperation | undefined {
  try {
    return JSON.parse(sessionStorage.getItem(base + '/confirmation') ?? 'null') ?? undefined;
  } catch {
    return undefined;
  }
}
function RecentOperations({
  base,
  canEdit,
  tracked,
  locationId,
}: {
  base: string;
  canEdit: boolean;
  tracked?: ConfirmedOperation;
  locationId?: string;
}) {
  const path = base + '/actions';
  const records = useResource<OperationRecord[]>(
    locationId ? path + '?' + new URLSearchParams({ locationId }) : path,
    3000,
    (rows) => rows.every((row) => row.status !== 'PROCESSING'),
  );
  const linkedId =
    !locationId && new URLSearchParams(window.location.hash.split('?')[1]).get('operationId');
  const detailId = linkedId || tracked?.requestId;
  const savedPath = detailId ? path + '/' + encodeURIComponent(detailId) : null;
  const saved = useResource<OperationRecord>(savedPath, 3000, (row) => row.status !== 'PROCESSING');
  const [error, setError] = useState(''),
    [busy, setBusy] = useState(false);
  const recent = records.data ?? [];
  const rows =
    saved.data && !recent.some((r) => r.id === saved.data?.id) ? [saved.data, ...recent] : recent;
  async function update(id?: string) {
    setBusy(true);
    setError('');
    try {
      if (id) await post(path + '/' + id + '/check', {});
      else if (tracked) await post(path, tracked);
      refreshResourceLists(base);
      await Promise.all([records.reload(), saved.reload()]);
    } catch (e) {
      setError(message(e));
    } finally {
      setBusy(false);
    }
  }
  return (
    <details className="runtime-history" open={detailId ? true : undefined}>
      <summary>最近启停操作</summary>
      <RefreshButton onClick={() => void Promise.all([records.reload(), saved.reload()])} />
      <ErrorBanner error={records.error || (linkedId ? saved.error : undefined) || error} />
      {!linkedId && tracked && saved.error && !rows.some((r) => r.id === tracked.requestId) && (
        <div role="status">
          上次确认的请求尚未取得回执。<code>{tracked.requestId}</code>
          {canEdit && (
            <button
              className="button secondary small"
              type="button"
              disabled={busy}
              onClick={() => void update()}
            >
              重试原请求
            </button>
          )}
        </div>
      )}
      {records.data?.length === 0 && !saved.data && <p className="mini-empty">暂无操作记录</p>}
      <ul>
        {rows.map((row) => (
          <li key={row.id}>
            {linkedId === row.id && <span className="tag">关联变更</span>}
            {row.id === tracked?.requestId && (
              <span className="tag" title={'操作编号 ' + row.id}>
                上次确认
              </span>
            )}{' '}
            {formatTime(row.created_at)} · {row.name}{' '}
            {row.type === 'DOCKER' && <code>{row.instance_id.slice(0, 12)}</code>} ·{' '}
            {actionNames[row.action]} · {operationLabels[row.status]}
            {row.observed && (
              <span>
                {' '}
                · 当前状态{' '}
                {monitorStatusNames[row.observed as keyof typeof monitorStatusNames] ??
                  { MISSING: '实例已消失', UNAVAILABLE: '无法读取' }[row.observed] ??
                  row.observed}
              </span>
            )}
            {canEdit && (
              <button
                type="button"
                disabled={busy}
                className="button secondary small"
                onClick={() => void update(row.id)}
              >
                核对实例状态
              </button>
            )}
          </li>
        ))}
      </ul>
    </details>
  );
}
interface MonitorScope {
  monitorId: string;
  revision: number;
  locationId: string;
  name: string;
  projectId: string | null;
}
export interface RuntimeService {
  binding?: string;
  composeProject?: string;
  id: string;
  name: string;
  type: RuntimeType;
  status: 'RUNNING' | 'FAILED' | 'STOPPED' | 'RESTARTING' | 'UNKNOWN';
  detail: string;
  image: string | null;
  active: boolean;
  associations: RuntimeAssociation[];
}
export interface Inventory {
  items: RuntimeService[];
  errors: { type: RuntimeType; message: string }[];
  observedAt: number;
}

function runtimeMatches(item: RuntimeService, filters: ServiceFilters) {
  if (filters.instanceId && item.id !== filters.instanceId) return false;
  if (filters.status && item.status !== filters.status) return false;
  const associations = filters.projectId
    ? item.associations.filter((a) => !a.candidate && a.projectId === filters.projectId)
    : item.associations;
  if (filters.projectId && !associations.length) return false;
  if (
    filters.monitoring &&
    associations.some((a) => a.monitorEnabled) !== (filters.monitoring === 'on')
  )
    return false;
  const needle = filters.q.trim().toLocaleLowerCase();
  return (
    !needle ||
    [
      item.name,
      item.id,
      item.image,
      item.detail,
      ...associations.flatMap((a) => [a.projectName, a.serviceName, a.monitorName]),
    ].some((value) => value?.toLocaleLowerCase().includes(needle))
  );
}

function RuntimeLogs({
  base,
  item,
  serverName,
  scope,
  onClose,
}: {
  base: string;
  item: RuntimeService;
  serverName: string;
  scope?: MonitorScope;
  onClose: () => void;
}) {
  const [limit, setLimit] = useState('50');
  const [follow, setFollow] = useState(false);
  const terminal = useRef<HTMLPreElement>(null);
  const atBottom = useRef(true);
  const params = new URLSearchParams({ type: item.type, id: item.id, limit });
  if (item.binding) params.set('binding', item.binding);
  const logs = useRuntimeLogTail(base + '/logs?' + params, follow);
  useEffect(() => {
    const el = terminal.current;
    if (el && atBottom.current) el.scrollTop = el.scrollHeight;
  }, [logs.data?.lines]);
  return (
    <Modal
      wide
      title={item.name + ' · 日志'}
      description={[
        scope?.name,
        serverName,
        runtimeLabels[item.type],
        item.type === 'DOCKER' && item.id.slice(0, 12),
      ]
        .filter(Boolean)
        .join(' · ')}
      onClose={onClose}
    >
      <div className="form-body runtime-log-body">
        <div className="runtime-log-tools">
          <Field label="最近行数">
            <select value={limit} onChange={(e) => setLimit(e.target.value)}>
              {['50', '100', '200'].map((v) => (
                <option key={v} value={v}>
                  {v} 行
                </option>
              ))}
            </select>
          </Field>
          <label className="runtime-follow">
            <input type="checkbox" checked={follow} onChange={(e) => setFollow(e.target.checked)} />
            跟随日志
          </label>
          <RefreshButton onClick={logs.reload} />
          {scope && (
            <a
              className="text-link"
              href={
                '#' +
                serviceMonitorLogPath(scope.monitorId, scope.locationId) +
                '&' +
                new URLSearchParams({ instance: item.id })
              }
            >
              查看该实例的采集历史
            </a>
          )}
          {logs.data && <small>读取于 {formatTime(logs.data.observedAt)}</small>}
        </div>
        <ErrorBanner error={logs.error} retry={logs.reload} />
        {logs.loading ? (
          <Loading />
        ) : (
          logs.data && (
            <pre
              className="task-logs"
              ref={terminal}
              tabIndex={0}
              onScroll={(e) => {
                const el = e.currentTarget;
                atBottom.current = el.scrollHeight - el.clientHeight - el.scrollTop < 12;
              }}
            >
              {logs.data.lines.length ? logs.data.lines.join('\n') : '暂无日志'}
            </pre>
          )
        )}
      </div>
    </Modal>
  );
}

function RuntimeRows({
  items,
  base,
  serverId,
  serverName,
  canEdit,
  reload,
  track,
  scope,
}: {
  scope?: MonitorScope;
  items: RuntimeService[];
  base: string;
  serverId: string;
  serverName: string;
  canEdit: boolean;
  reload: () => Promise<void>;
  track: (request: ConfirmedOperation) => void;
}) {
  const containers = useModule('containers');
  const delivery = useModule('delivery');
  const [page, setPage] = useState(0);
  const [reverse, setReverse] = useState<RuntimeService>();
  const [recreate, setRecreate] = useState<RuntimeService>();
  const [rename, setRename] = useState<{ item: RuntimeService; value: string }>();
  const [mountId, setMountId] = useState<string>();
  const [logs, setLogs] = useState<RuntimeService>();
  const [pending, setPending] = useState<{
    item: RuntimeService;
    action: RuntimeAction;
    requestId: string;
    missingReceipt?: boolean;
    newName?: string;
  }>();
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  const [notice, setNotice] = useState('');
  const pages = Math.ceil(items.length / 25);
  const current = Math.min(page, Math.max(0, pages - 1));
  async function execute() {
    if (!canEdit || !pending || busy) return;
    setBusy(true);
    setError('');
    setNotice('');
    try {
      const { item, action, requestId } = pending;
      const payload = {
        id: item.id,
        type: item.type,
        action,
        requestId,
        ...(item.binding && { binding: item.binding }),
        ...(pending.newName && { newName: pending.newName }),
      };
      track(payload);
      const record = await post<OperationRecord>(base + '/actions', payload);
      setNotice(
        [item.name, actionNames[action], operationLabels[record.status], record.failure]
          .filter(Boolean)
          .join(' · '),
      );
      setPending(undefined);
      refreshResourceLists(base + '/actions', base + '/actions/' + requestId);
      await reload();
    } catch (cause) {
      if (cause instanceof ApiError && cause.status < 500) {
        setError(message(cause));
      } else {
        setPending({ ...pending, missingReceipt: true });
        setError('未收到执行回执。可重试原请求，或在「最近启停操作」中核对上次确认的结果。');
        refreshResourceLists(base + '/actions', base + '/actions/' + pending.requestId);
      }
    } finally {
      setBusy(false);
    }
  }
  function confirm(item: RuntimeService, action: RuntimeAction) {
    setError('');
    setPending({ item, action, requestId: newRequestId() });
  }
  return (
    <>
      {notice && (
        <p className="runtime-notice" role="status">
          {notice}
        </p>
      )}
      {items.length ? (
        <ul className="runtime-list">
          {items.slice(current * 25, (current + 1) * 25).map((item) => {
            const active = item.active;
            return (
              <li key={item.type + ':' + item.id}>
                <div className="runtime-identity">
                  <strong title={item.name}>{item.name}</strong>
                  {scope && item.type === 'DOCKER' && (
                    <code title={item.id}>{item.id.slice(0, 12)}</code>
                  )}
                  <small title={item.image ?? item.detail}>
                    {runtimeLabels[item.type]}
                    {item.image && ' · ' + item.image}
                  </small>
                </div>
                <div className="runtime-state">
                  <span className={'status ' + monitorStatusTone(item.status)}>
                    {monitorStatusNames[item.status]}
                  </span>
                  {item.detail && <small title={item.detail}>{item.detail}</small>}
                </div>
                <div className="runtime-relations">
                  {scope ? (
                    <>
                      <span>{scope.name}</span>
                      <small>
                        {item.associations[0]?.projectName || '独立接入'} ·{' '}
                        {item.associations[0]?.monitorEnabled ? '监控中' : '未开启监控'}
                      </small>
                    </>
                  ) : (
                    (item.associations.length ? item.associations : [undefined]).map(
                      (association) => (
                        <RuntimeMonitorControls
                          key={
                            association?.locationId ??
                            association?.monitorId ??
                            association?.serviceId ??
                            'new'
                          }
                          serverId={serverId}
                          type={item.type}
                          name={item.name}
                          association={association}
                          canEdit={canEdit}
                          reload={reload}
                        />
                      ),
                    )
                  )}
                </div>
                {containers && (
                  <div className="runtime-actions">
                    {!scope && item.type === 'DOCKER' && (
                      <a
                        className="button secondary small"
                        href={
                          '#/images?' +
                          new URLSearchParams({ serverId, containerId: item.id, diagnose: '1' })
                        }
                      >
                        关联诊断
                      </a>
                    )}
                    {!scope && item.type === 'DOCKER' && (
                      <button
                        type="button"
                        className="button secondary small"
                        onClick={() => setMountId(item.id)}
                      >
                        挂载
                      </button>
                    )}
                    <button
                      className="button secondary small"
                      type="button"
                      onClick={() => setLogs(item)}
                    >
                      <ScrollText size={14} />
                      查看日志
                    </button>
                    {scope && item.type === 'DOCKER' && item.binding && (
                      <button
                        type="button"
                        className="button secondary small"
                        onClick={() => setReverse(item)}
                      >
                        还原运行命令
                      </button>
                    )}
                    {canEdit && (
                      <>
                        {scope &&
                          item.type === 'DOCKER' &&
                          item.binding &&
                          (item.composeProject ? (
                            <small>
                              Compose 项目 · {item.composeProject}，请在项目发布中调整。
                            </small>
                          ) : (
                            <button
                              type="button"
                              className="button secondary small"
                              disabled={
                                busy || !['RUNNING', 'STOPPED', 'FAILED'].includes(item.status)
                              }
                              onClick={() => setRecreate(item)}
                            >
                              按原配置重建
                            </button>
                          ))}
                        {!scope &&
                          item.type === 'DOCKER' &&
                          (item.composeProject ? (
                            <small>
                              Compose 项目 · {item.composeProject}
                              {' · '}
                              {delivery && <a href="#/projects">项目发布</a>}
                            </small>
                          ) : (
                            <details>
                              <summary>更多操作</summary>
                              <button
                                type="button"
                                className="button secondary small"
                                disabled={busy}
                                onClick={() => setRecreate(item)}
                              >
                                重建容器
                              </button>
                              <button
                                type="button"
                                className="button secondary small"
                                disabled={busy}
                                onClick={() => setRename({ item, value: item.name })}
                              >
                                重命名
                              </button>
                              <button
                                type="button"
                                className="button danger small"
                                disabled={
                                  busy ||
                                  item.active ||
                                  !['STOPPED', 'FAILED'].includes(item.status)
                                }
                                onClick={() => confirm(item, 'REMOVE')}
                              >
                                删除已停止容器
                              </button>
                            </details>
                          ))}
                        <button
                          className="button secondary small"
                          type="button"
                          disabled={busy || (!!scope && item.status === 'UNKNOWN')}
                          onClick={() => confirm(item, active ? 'STOP' : 'START')}
                        >
                          {active ? <Square size={13} /> : <Play size={14} />}{' '}
                          {active ? '停止' : '启动'}
                        </button>
                        <button
                          className="button secondary small"
                          type="button"
                          disabled={busy || (!!scope && (!active || item.status === 'UNKNOWN'))}
                          onClick={() => confirm(item, 'RESTART')}
                        >
                          <RotateCw size={14} />
                          重启
                        </button>
                      </>
                    )}
                  </div>
                )}
              </li>
            );
          })}
        </ul>
      ) : (
        <p className="mini-empty">
          {scope ? '没有匹配当前绑定的实例，请刷新并核对部署位置。' : '没有符合条件的服务实例'}
        </p>
      )}
      {pages > 1 && (
        <div className="runtime-pagination">
          <button
            className="button secondary small"
            disabled={!current}
            type="button"
            onClick={() => setPage(current - 1)}
          >
            上一页
          </button>
          <span>
            {current + 1} / {pages}
          </span>
          <button
            className="button secondary small"
            disabled={current + 1 >= pages}
            type="button"
            onClick={() => setPage(current + 1)}
          >
            下一页
          </button>
        </div>
      )}
      {reverse?.binding && (
        <ContainerConfigDialog
          serverId={serverId}
          instances={[reverse]}
          source={{ ...reverse, binding: reverse.binding, serverName: serverName || serverId }}
          close={() => setReverse(undefined)}
        />
      )}
      {recreate && (
        <RecreationDialog
          host={serverId}
          item={recreate}
          serverName={serverName}
          scope={scope}
          close={() => {
            setRecreate(undefined);
            void reload();
          }}
        />
      )}
      {mountId && (
        <MountReportDialog
          host={serverId}
          instance={mountId}
          canEdit={canEdit}
          close={() => setMountId(undefined)}
        />
      )}
      {logs && (
        <RuntimeLogs
          base={base}
          item={logs}
          scope={scope}
          serverName={serverName}
          onClose={() => setLogs(undefined)}
        />
      )}
      {rename && (
        <Modal
          title="重命名容器"
          description={rename.item.name}
          onClose={() => setRename(undefined)}
        >
          <form
            className="form-body"
            onSubmit={(e) => {
              e.preventDefault();
              setPending({
                item: rename.item,
                action: 'RENAME',
                newName: rename.value,
                requestId: newRequestId(),
              });
              setRename(undefined);
            }}
          >
            <Field label="新名称">
              <input
                required
                pattern="[a-zA-Z0-9][a-zA-Z0-9_.\-]{0,127}"
                value={rename.value}
                onChange={(e) => setRename({ ...rename, value: e.target.value })}
              />
            </Field>
            <button
              type="submit"
              className="button primary"
              disabled={rename.item.name === rename.value}
            >
              继续
            </button>
          </form>
        </Modal>
      )}
      {pending && (
        <Confirm
          title={actionNames[pending.action] + '服务'}
          description={
            (scope ? '服务「' + scope.name + '」 · ' : '') +
            '在「' +
            (serverName || serverId) +
            '」上' +
            actionNames[pending.action] +
            ' ' +
            runtimeLabels[pending.item.type] +
            ' 服务「' +
            pending.item.name +
            (scope && pending.item.type === 'DOCKER' ? ' · ' + pending.item.id.slice(0, 12) : '') +
            '」' +
            (pending.action === 'RENAME'
              ? '为「' + pending.newName + '」？'
              : pending.action === 'REMOVE'
                ? '？删除后保留卷，容器可写层会丢失。'
                : '？')
          }
          label={pending.missingReceipt ? '重试原请求' : actionNames[pending.action]}
          destructive={pending.action === 'STOP' || pending.action === 'REMOVE'}
          onClose={() => setPending(undefined)}
          onConfirm={() => void execute()}
          error={error}
          busy={busy}
        />
      )}
    </>
  );
}

export function RuntimeServiceList({
  serverId,
  serverName,
  filters,
  canEdit,
  scope,
}: {
  scope?: MonitorScope;
  serverId: string;
  serverName: string;
  filters: ServiceFilters;
  canEdit: boolean;
}) {
  const containers = useModule('containers');
  const base = '/servers/' + encodeURIComponent(serverId) + '/runtime-services';
  const [history, setHistory] = useState(false);
  const [configs, setConfigs] = useState(false);
  const [mounts, setMounts] = useState(false);
  const trackingKey = scope ? base + '/locations/' + scope.locationId : base;
  const [tracked, setTracked] = useState(() => readConfirmation(trackingKey));
  function track(request: ConfirmedOperation) {
    try {
      sessionStorage.setItem(trackingKey + '/confirmation', JSON.stringify(request));
    } catch {
      /* The open tab still retains this confirmation. */
    }
    setTracked(request);
  }
  const list = useResource<Inventory>(base + (filters.type ? '?type=' + filters.type : ''));
  const unsupported =
    scope &&
    list.data?.items.some((item) =>
      item.associations.some(
        (link) =>
          link.locationId === scope.locationId &&
          link.monitorId === scope.monitorId &&
          !link.binding,
      ),
    );
  const items = (list.error ? [] : (list.data?.items ?? []))
    .filter((item) => runtimeMatches(item, filters))
    .flatMap((item) => {
      if (!scope) return [item];
      const match = item.associations.find(
        (link) =>
          !link.candidate &&
          link.locationId === scope.locationId &&
          link.monitorId === scope.monitorId &&
          link.monitorRevision === scope.revision,
      );
      if (!match?.binding) return [];
      return [{ ...item, binding: match.binding, associations: [match] }];
    });
  return (
    <Section
      title={serverName ? serverName + ' · 服务清单' : '服务器服务清单'}
      subtitle={
        list.data && items.length + ' 个实例 · 最近读取 ' + formatTime(list.data.observedAt)
      }
      action={
        <button
          className="button secondary small"
          disabled={list.loading}
          type="button"
          onClick={list.reload}
        >
          <RefreshCw size={15} />
          刷新清单
        </button>
      }
    >
      <ErrorBanner error={list.error} retry={list.reload} />
      {containers && !scope && filters.type !== 'SYSTEMD' && (
        <button type="button" className="button secondary small" onClick={() => setMounts(true)}>
          Docker 挂载盘点
        </button>
      )}
      {containers && !scope && filters.type !== 'SYSTEMD' && (
        <button
          type="button"
          className="button secondary small"
          disabled={!list.data?.items.some((i) => i.type === 'DOCKER')}
          onClick={() => setConfigs(true)}
        >
          导出与对比容器配置
        </button>
      )}
      {containers && !unsupported && canEdit && filters.type !== 'SYSTEMD' && (
        <button type="button" className="button secondary small" onClick={() => setHistory(true)}>
          容器重建记录
        </button>
      )}
      {containers && !scope && canEdit && filters.type !== 'SYSTEMD' && (
        <a className="button secondary small" href={'#/images/app-transfers?serverId=' + serverId}>
          备份与迁移容器
        </a>
      )}
      {history && (
        <RecreationHistory
          host={serverId}
          locationId={scope?.locationId}
          serverName={serverName}
          close={() => {
            setHistory(false);
            void list.reload();
          }}
        />
      )}
      {configs && (
        <ContainerConfigDialog
          serverId={serverId}
          instances={(list.data?.items ?? []).filter((i) => i.type === 'DOCKER')}
          close={() => setConfigs(false)}
        />
      )}
      {mounts && (
        <MountReportDialog
          key={serverId}
          host={serverId}
          canEdit={canEdit}
          close={() => setMounts(false)}
        />
      )}
      {!containers ? null : unsupported ? (
        <ErrorBanner error="当前 API 无法核对服务与实例绑定，请使用更新后的 Go API，或从服务器服务清单查看。" />
      ) : (
        <RecentOperations
          base={base}
          canEdit={canEdit}
          tracked={tracked}
          locationId={scope?.locationId}
        />
      )}
      {list.data?.errors.map((e) => (
        <ErrorBanner
          key={e.type}
          error={runtimeLabels[e.type] + ' · ' + e.message}
          retry={list.reload}
        />
      ))}
      {list.loading ? (
        <Loading />
      ) : (
        list.data &&
        !unsupported &&
        !list.error && (
          <RuntimeRows
            key={JSON.stringify([serverId, filters])}
            items={items}
            base={base}
            serverId={serverId}
            serverName={serverName}
            canEdit={canEdit}
            reload={list.reload}
            track={track}
            scope={scope}
          />
        )
      )}
    </Section>
  );
}
