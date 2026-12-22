import { ImpactButton, ImpactReport, type Impact } from './MaintenanceImpact';
import { useState } from 'react';
import type { FormEvent } from 'react';
import { Plus } from 'lucide-react';
import { ApiError, formatTime, message, post, useResource } from '../../api';
import {
  Confirm,
  ErrorBanner,
  Field,
  Loading,
  Modal,
  RefreshButton,
  Section,
} from '../../components';
import { serviceMonitorPath } from '../service-monitor/service-monitor-route';

type Target = { id: string; name: string };
type Scope = 'SERVER' | 'GROUP' | 'NODE';
type Preview = {
  impact?: Impact;
  scopeType: Scope;
  scopeId: string;
  scopeName: string;
  revision: string;
  servers: Target[];
  locations: {
    id: string;
    monitorId: string;
    monitorName: string;
    serverId: string;
    type: 'SYSTEMD' | 'DOCKER';
  }[];
};
type Maintenance = Pick<Preview, 'scopeType' | 'scopeId' | 'scopeName' | 'servers'> & {
  id: string;
  startsAt: number;
  endsAt: number;
  endedAt: number | null;
  reason: string;
  state: 'SCHEDULED' | 'ACTIVE' | 'ENDED';
};
const windowsPath = '/maintenance-windows';
const stateNames = { SCHEDULED: '已计划', ACTIVE: '维护中', ENDED: '已结束' };
const scopeNames = { SERVER: '服务器', GROUP: '服务器分组', NODE: '设备节点' };

function localDateTime(date: Date) {
  return new Date(date.getTime() - date.getTimezoneOffset() * 60_000).toISOString().slice(0, 16);
}

function WindowEditor({
  servers,
  groups,
  windows,
  onClose,
  onCreated,
}: {
  servers: Target[];
  groups: Target[];
  windows: Maintenance[];
  onClose: () => void;
  onCreated: () => void;
}) {
  const [scope, setScope] = useState<Scope>('SERVER');
  const [term, setTerm] = useState('');
  const modules = useResource<{ enabled: string[] }>('/modules');
  const devices = useResource<import('../nodes/model').Page>(
    scope === 'NODE' ? '/nodes?pageSize=100&q=' + encodeURIComponent(term) : null,
  );
  const [start] = useState(() => new Date());
  const [preview, setPreview] = useState<Preview & { startsAt: number; endsAt: number }>();
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  const positions = new Map<string, Preview['locations']>();
  for (const location of preview?.locations ?? []) {
    const list = positions.get(location.serverId);
    if (list) list.push(location);
    else positions.set(location.serverId, [location]);
  }

  const selectedServers = new Set(preview?.servers.map((server) => server.id));
  const overlaps = preview
    ? windows.filter(
        (item) =>
          item.state !== 'ENDED' &&
          item.startsAt < preview.endsAt &&
          preview.startsAt < item.endsAt &&
          (scope === 'NODE'
            ? item.scopeType === 'NODE' && item.scopeId === preview.scopeId
            : item.servers.some((server) => selectedServers.has(server.id))),
      )
    : [];

  async function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (busy) return;
    const form = new FormData(event.currentTarget);
    const scopeId = String(form.get('scopeId'));
    const startsAt = new Date(String(form.get('startsAt'))).getTime();
    const endsAt = new Date(String(form.get('endsAt'))).getTime();
    const reason = String(form.get('reason')).trim();
    if (
      !reason ||
      !Number.isFinite(startsAt) ||
      !Number.isFinite(endsAt) ||
      endsAt <= startsAt ||
      endsAt <= Date.now()
    ) {
      setError('请填写维护原因，结束时间须晚于开始时间和当前时间。');
      return;
    }
    setBusy(true);
    setError('');
    try {
      if (preview) {
        await post(windowsPath, {
          scopeType: scope,
          scopeId,
          startsAt,
          endsAt,
          reason,
          revision: preview.revision,
        });
        onCreated();
      } else {
        const coverage = await post<Preview>(windowsPath + '/preview', {
          scopeType: scope,
          scopeId,
        });
        const impact =
          coverage.servers.length && coverage.servers.length <= 250
            ? await post<Impact>(windowsPath + '/impact', {
                serverIds: coverage.servers.map((s) => s.id),
                startsAt,
                endsAt,
              })
            : undefined;
        setPreview({ ...coverage, impact, startsAt, endsAt });
      }
    } catch (cause) {
      if (cause instanceof ApiError && cause.status === 409) setPreview(undefined);
      setError(message(cause));
    } finally {
      setBusy(false);
    }
  }

  return (
    <Modal
      title="新建维护窗口"
      description="维护期间照常采样、执行任务，暂停发送受影响位置的监控通知。"
      onClose={onClose}
      busy={busy}
      wide
    >
      <form
        onSubmit={submit}
        onChange={() => {
          setPreview(undefined);
          setError('');
        }}
      >
        <div className="form-body">
          <div className="form-grid">
            <Field label="范围类型">
              <select
                aria-label="范围类型"
                value={scope}
                disabled={busy}
                onChange={(event) => setScope(event.target.value as Scope)}
              >
                <option value="SERVER">服务器</option>
                <option value="GROUP">服务器分组</option>
                {modules.data?.enabled.includes('nodes') && <option value="NODE">设备节点</option>}
              </select>
            </Field>
            {scope === 'NODE' && (
              <Field label="查找设备">
                <input
                  value={term}
                  onChange={(e) => setTerm(e.target.value)}
                  placeholder="输入名称可缩小范围"
                />
              </Field>
            )}
            {scope === 'NODE' && devices.error && (
              <ErrorBanner error={devices.error} retry={devices.reload} />
            )}
            <Field label={scopeNames[scope]} required>
              <select
                aria-label={scopeNames[scope]}
                name="scopeId"
                key={scope}
                required
                defaultValue=""
                disabled={busy}
              >
                <option value="">选择{scopeNames[scope]}</option>
                {(scope === 'NODE'
                  ? (devices.data?.items.filter((n) => n.typeId !== 'server') ?? [])
                  : scope === 'SERVER'
                    ? servers
                    : groups
                ).map((item) => (
                  <option key={item.id} value={item.id}>
                    {item.name}
                  </option>
                ))}
              </select>
            </Field>
            <Field label="开始时间" required>
              <input
                type="datetime-local"
                name="startsAt"
                required
                disabled={busy}
                defaultValue={localDateTime(start)}
              />
            </Field>
            <Field label="结束时间" required>
              <input
                type="datetime-local"
                name="endsAt"
                required
                disabled={busy}
                defaultValue={localDateTime(new Date(start.getTime() + 3_600_000))}
              />
            </Field>
          </div>
          <Field label="维护原因" required>
            <input name="reason" required maxLength={300} disabled={busy} />
          </Field>
          {preview && (
            <div className="maintenance-preview" role="region" aria-label="覆盖预览">
              {preview.impact && <ImpactReport value={preview.impact} />}
              {scope === 'NODE' ? (
                <>
                  <strong>{preview.scopeName} · 设备节点</strong>
                  <p className="field-note">
                    窗口内继续记录采样和告警，暂停此设备的执行链站内通知。
                    {overlaps.length > 0 && '已有 ' + overlaps.length + ' 个时间重叠的维护窗口。'}
                  </p>
                </>
              ) : (
                <>
                  {preview.servers.length > 250 && (
                    <p className="field-note">
                      本组超过 250 台。可从「维护前影响预览」分批查看业务影响。
                    </p>
                  )}
                  <strong>
                    将覆盖 {preview.servers.length} 台服务器、当前 {preview.locations.length}{' '}
                    个监控位置
                  </strong>
                  <p className="field-note">
                    服务器范围在确认时固定。窗口内这些主机新增的监控位置也会暂停通知。
                  </p>
                  {overlaps.length > 0 && (
                    <div>
                      <strong>有 {overlaps.length} 个窗口与所选主机和时间重叠</strong>
                      {overlaps.map((item) => (
                        <div key={item.id}>
                          {item.scopeName} · {formatTime(item.startsAt)} 至{' '}
                          {formatTime(item.endsAt)}
                        </div>
                      ))}
                      <p className="field-note">
                        同一台服务器上的最后一个有效窗口结束后，仍持续的故障会恢复通知。
                      </p>
                    </div>
                  )}
                  <div className="table-scroll">
                    <table>
                      <thead>
                        <tr>
                          <th>服务器</th>
                          <th>监控位置</th>
                        </tr>
                      </thead>
                      <tbody>
                        {preview.servers.map((server) => (
                          <tr key={server.id}>
                            <td>{server.name}</td>
                            <td>
                              {positions.get(server.id)?.map((loc) => (
                                <div key={loc.id}>
                                  <a
                                    className="text-link"
                                    href={'#' + serviceMonitorPath(loc.monitorId, loc.id)}
                                    target="_blank"
                                    rel="noreferrer"
                                  >
                                    {loc.monitorName} ·{' '}
                                    {loc.type === 'SYSTEMD' ? 'systemd' : 'Docker'}
                                  </a>
                                </div>
                              )) ?? '暂无监控位置'}
                            </td>
                          </tr>
                        ))}
                      </tbody>
                    </table>
                  </div>
                </>
              )}
            </div>
          )}
          <ErrorBanner error={error} />
        </div>
        <div className="modal-footer">
          <button type="button" className="button secondary" disabled={busy} onClick={onClose}>
            取消
          </button>
          <button
            type="submit"
            className="button primary"
            disabled={busy || (preview && scope !== 'NODE' && !preview.servers.length)}
          >
            {busy ? '正在处理…' : preview ? '确认创建' : '预览覆盖范围'}
          </button>
        </div>
      </form>
    </Modal>
  );
}

export function MaintenanceWindows({
  servers,
  groups,
  groupsError,
  reloadGroups,
}: {
  servers: Target[];
  groups: Target[];
  groupsError: string;
  reloadGroups: () => void;
}) {
  const windows = useResource<Maintenance[]>(windowsPath, 15000);
  const [creating, setCreating] = useState(false);
  const [ending, setEnding] = useState<Maintenance>();
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  async function end() {
    if (!ending || busy) return;
    setBusy(true);
    setError('');
    try {
      await post(windowsPath + '/' + encodeURIComponent(ending.id) + '/end');
      setEnding(undefined);
      await windows.reload();
    } catch (cause) {
      setError(message(cause));
    } finally {
      setBusy(false);
    }
  }

  return (
    <Section
      title="维护窗口"
      action={
        <div className="row-actions">
          <ImpactButton servers={servers} groups={groups} />
          <RefreshButton onClick={windows.reload} />
          <button type="button" className="button primary" onClick={() => setCreating(true)}>
            <Plus size={16} />
            新建窗口
          </button>
        </div>
      }
    >
      <ErrorBanner error={groupsError} retry={reloadGroups} />
      <ErrorBanner error={windows.error} retry={windows.reload} />
      {windows.loading ? (
        <Loading />
      ) : windows.data?.length ? (
        <div className="table-scroll">
          <table>
            <thead>
              <tr>
                <th>覆盖范围</th>
                <th>时间</th>
                <th>维护原因</th>
                <th>状态</th>
                <th>操作</th>
              </tr>
            </thead>
            <tbody>
              {windows.data.map((item) => (
                <tr key={item.id}>
                  <td>
                    {item.scopeType === 'GROUP' ? (
                      <details>
                        <summary>
                          {item.scopeName} · {item.servers.length} 台服务器
                        </summary>
                        {item.servers.map((server) => (
                          <div key={server.id}>{server.name}</div>
                        ))}
                      </details>
                    ) : (
                      (item.scopeType === 'NODE' ? '设备 · ' : '') + item.scopeName
                    )}
                  </td>
                  <td>
                    {formatTime(item.startsAt)} 至 {formatTime(item.endsAt)}
                    {item.endedAt !== null && (
                      <div className="muted">{formatTime(item.endedAt)} 提前结束</div>
                    )}
                  </td>
                  <td>{item.reason}</td>
                  <td>{stateNames[item.state]}</td>
                  <td>
                    {item.state !== 'ENDED' && (
                      <button
                        type="button"
                        className="text-button"
                        onClick={() => {
                          setEnding(item);
                          setError('');
                        }}
                      >
                        {item.state === 'ACTIVE' ? '提前结束' : '取消计划'}
                      </button>
                    )}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      ) : (
        !windows.error && <p className="mini-empty">暂无维护窗口</p>
      )}
      {creating && (
        <WindowEditor
          servers={servers}
          groups={groups}
          windows={windows.data ?? []}
          onClose={() => setCreating(false)}
          onCreated={() => {
            setCreating(false);
            void windows.reload();
          }}
        />
      )}
      {ending && (
        <Confirm
          title={ending.state === 'ACTIVE' ? '提前结束维护窗口' : '取消计划中的窗口'}
          description={
            '结束「' + ending.scopeName + '」的这次维护安排？主机上的其他有效窗口会继续抑制通知。'
          }
          error={error}
          busy={busy}
          onClose={() => setEnding(undefined)}
          onConfirm={() => void end()}
          label="结束窗口"
        />
      )}
    </Section>
  );
}
