import { useEffect, useRef, useState } from 'react';
import { Play, RefreshCw, RotateCw, ScrollText, Square } from 'lucide-react';
import { formatTime, message, post, useResource } from '../../api';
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
import type { ServiceFilters } from './ServiceManagementList';

type RuntimeAction = 'START' | 'STOP' | 'RESTART';
const actionNames = { START: '启动', STOP: '停止', RESTART: '重启' };
interface RuntimeService {
  id: string;
  name: string;
  type: RuntimeType;
  status: 'RUNNING' | 'FAILED' | 'STOPPED' | 'RESTARTING' | 'UNKNOWN';
  detail: string;
  image: string | null;
  active: boolean;
  associations: RuntimeAssociation[];
}
interface Inventory {
  items: RuntimeService[];
  errors: { type: RuntimeType; message: string }[];
  observedAt: number;
}

function runtimeMatches(item: RuntimeService, filters: ServiceFilters) {
  if (filters.status && item.status !== filters.status) return false;
  const associations = filters.projectId
    ? item.associations.filter((a) => a.projectId === filters.projectId)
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
  onClose,
}: {
  base: string;
  item: RuntimeService;
  serverName: string;
  onClose: () => void;
}) {
  const [limit, setLimit] = useState('50');
  const [follow, setFollow] = useState(false);
  const terminal = useRef<HTMLPreElement>(null);
  const atBottom = useRef(true);
  const params = new URLSearchParams({ type: item.type, id: item.id, limit });
  const logs = useRuntimeLogTail(base + '/logs?' + params, follow);
  useEffect(() => {
    const el = terminal.current;
    if (el && atBottom.current) el.scrollTop = el.scrollHeight;
  }, [logs.data?.lines]);
  return (
    <Modal
      wide
      title={item.name + ' · 日志'}
      description={[serverName, runtimeLabels[item.type]].filter(Boolean).join(' · ')}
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
}: {
  items: RuntimeService[];
  base: string;
  serverId: string;
  serverName: string;
  canEdit: boolean;
  reload: () => Promise<void>;
}) {
  const [page, setPage] = useState(0);
  const [logs, setLogs] = useState<RuntimeService>();
  const [pending, setPending] = useState<{ item: RuntimeService; action: RuntimeAction }>();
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
      const { item, action } = pending;
      await post(base + '/actions', { id: item.id, type: item.type, action });
      setNotice(item.name + ' 已执行' + actionNames[action] + '操作');
      setPending(undefined);
      await reload();
    } catch (cause) {
      setError(message(cause));
    } finally {
      setBusy(false);
    }
  }
  function confirm(item: RuntimeService, action: RuntimeAction) {
    setError('');
    setPending({ item, action });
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
                  {(item.associations.length ? item.associations : [undefined]).map(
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
                  )}
                </div>
                <div className="runtime-actions">
                  <button
                    className="button secondary small"
                    type="button"
                    onClick={() => setLogs(item)}
                  >
                    <ScrollText size={14} />
                    查看日志
                  </button>
                  {canEdit && (
                    <>
                      <button
                        className="button secondary small"
                        type="button"
                        disabled={busy}
                        onClick={() => confirm(item, active ? 'STOP' : 'START')}
                      >
                        {active ? <Square size={13} /> : <Play size={14} />}{' '}
                        {active ? '停止' : '启动'}
                      </button>
                      <button
                        className="button secondary small"
                        type="button"
                        disabled={busy}
                        onClick={() => confirm(item, 'RESTART')}
                      >
                        <RotateCw size={14} />
                        重启
                      </button>
                    </>
                  )}
                </div>
              </li>
            );
          })}
        </ul>
      ) : (
        <p className="mini-empty">没有符合条件的服务实例</p>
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
      {logs && (
        <RuntimeLogs
          base={base}
          item={logs}
          serverName={serverName}
          onClose={() => setLogs(undefined)}
        />
      )}
      {pending && (
        <Confirm
          title={actionNames[pending.action] + '服务'}
          description={
            '在「' +
            (serverName || serverId) +
            '」上' +
            actionNames[pending.action] +
            ' ' +
            runtimeLabels[pending.item.type] +
            ' 服务「' +
            pending.item.name +
            '」？'
          }
          label={actionNames[pending.action]}
          destructive={pending.action === 'STOP'}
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
}: {
  serverId: string;
  serverName: string;
  filters: ServiceFilters;
  canEdit: boolean;
}) {
  const base = '/servers/' + encodeURIComponent(serverId) + '/runtime-services';
  const list = useResource<Inventory>(base + (filters.type ? '?type=' + filters.type : ''));
  const items = (list.data?.items ?? []).filter((item) => runtimeMatches(item, filters));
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
        list.data && (
          <RuntimeRows
            key={JSON.stringify([serverId, filters])}
            items={items}
            base={base}
            serverId={serverId}
            serverName={serverName}
            canEdit={canEdit}
            reload={list.reload}
          />
        )
      )}
    </Section>
  );
}
