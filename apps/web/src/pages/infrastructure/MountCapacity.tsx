import { useEffect, useRef, useState, type FormEvent } from 'react';
import { api, formatTime, message, useResource } from '../../api';
import { ErrorBanner, Field, Form, Loading, Modal, RefreshButton } from '../../components';
import { MountAttributionReport } from './MountAttributionReport';
import type {
  AttributionReport,
  CapacityDetail,
  CapacityPolicy,
  MountReading,
} from './mount-capacity-data';
import { bytes, metricText, monitorStates } from './monitoring-data';
import './mount-capacity.css';

const forecasts = {
  ESTIMATED: '未知',
  INSUFFICIENT: '样本不足',
  NOT_GROWING: '未持续增长',
  DISCONTINUITY: '容量或采样变化，重新估算中',
  STALE: '等待新采样',
  READ_ONLY: '只读挂载',
};
const mountStates = {
  OK: { name: '正常', tone: 'green' },
  LOW: { name: '空间不足', tone: 'red' },
  UNKNOWN: { name: '未知', tone: 'gray' },
  READ_ONLY: { name: '只读', tone: 'gray' },
};

function CapacityPolicyEditor({
  policy,
  path,
  close,
  saved,
}: {
  policy: CapacityPolicy;
  path: string;
  close: () => void;
  saved: () => Promise<void>;
}) {
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  async function save(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    const form = new FormData(event.currentTarget);
    setBusy(true);
    setError('');
    try {
      await api(path, {
        method: 'PATCH',
        body: JSON.stringify({
          usedPercent: Number(form.get('usedPercent')),
          consecutiveSamples: Number(form.get('consecutiveSamples')),
        }),
      });
      await saved();
      close();
    } catch (err) {
      setError(message(err));
    } finally {
      setBusy(false);
    }
  }
  return (
    <Modal title="磁盘预警设置" onClose={close} busy={busy}>
      <Form busy={busy} error={error} onCancel={close} onSubmit={save}>
        <div className="form-grid">
          <Field label="使用率阈值（%）">
            <input
              type="number"
              name="usedPercent"
              min={1}
              max={100}
              defaultValue={policy.usedPercent}
              required
            />
          </Field>
          <Field label="连续采样次数">
            <input
              type="number"
              name="consecutiveSamples"
              min={1}
              max={20}
              defaultValue={policy.consecutiveSamples}
              required
            />
          </Field>
        </div>
        <p className="field-note">各挂载点独立判断，空间不足与恢复时发出站内通知。</p>
      </Form>
    </Modal>
  );
}

type Inspection = { mount: string; scope: 'directories' | 'attribution' };
type Reading = Inspection & { report?: AttributionReport; error?: string };

export function MountCapacity({
  serverId,
  canManage,
  mount,
  showAll,
}: {
  serverId: string;
  canManage: boolean;
  mount?: string;
  showAll: () => void;
}) {
  const path = '/monitoring/servers/' + encodeURIComponent(serverId) + '/capacity';
  const resource = useResource<CapacityDetail>(path, 30000);
  const [editing, setEditing] = useState(false);
  const [reading, setReading] = useState<Reading>();
  const request = useRef<AbortController | null>(null);
  useEffect(() => () => request.current?.abort(), []);
  function closeReport() {
    request.current?.abort();
    request.current = null;
    setReading(undefined);
  }
  async function inspect({ mount, scope }: Inspection) {
    if (request.current) return;
    const controller = new AbortController();
    request.current = controller;
    setReading({ mount, scope });
    try {
      const report = await api<AttributionReport>(path + '/' + scope, {
        method: 'POST',
        body: JSON.stringify({ mount }),
        signal: controller.signal,
      });
      if (!controller.signal.aborted) setReading({ mount, scope, report });
    } catch (err) {
      if (!controller.signal.aborted) setReading({ mount, scope, error: message(err) });
    } finally {
      if (request.current === controller) request.current = null;
    }
  }
  const data = resource.data;
  const rows = data?.mounts.filter((row) => !mount || row.mount === mount) ?? [];
  function growth(row: MountReading) {
    if (row.growthBytes === null) return '—';
    if (!row.growthBytes) return bytes(0);
    return (row.growthBytes > 0 ? '+' : '−') + bytes(Math.abs(row.growthBytes));
  }
  return (
    <section className="mount-capacity" aria-label="挂载点容量">
      <div className="mount-capacity-header">
        <div>
          <h3 className="field-title">{mount ? '挂载点 ' + mount : '挂载点容量'}</h3>
          {data && (
            <p className="field-note">
              {monitorStates[data.status]} · 最近成功采样 {formatTime(data.sampledAt)}
            </p>
          )}
        </div>
        <div className="row-actions">
          {mount && (
            <button className="text-button" type="button" onClick={showAll}>
              显示全部挂载点
            </button>
          )}
          {canManage && data && (
            <button
              className="button secondary small"
              type="button"
              onClick={() => setEditing(true)}
            >
              预警设置
            </button>
          )}
          <RefreshButton onClick={resource.reload} />
        </div>
      </div>
      <ErrorBanner error={resource.error} retry={resource.reload} />
      {resource.loading && !data && <Loading />}
      {data && (
        <>
          <p className="field-note">
            使用率达到 {data.policy.usedPercent}% 并持续 {data.policy.consecutiveSamples}{' '}
            次有效采样时预警。
          </p>
          {rows.length ? (
            <div className="table-scroll">
              <table aria-label="挂载点容量及增长">
                <thead>
                  <tr>
                    <th>挂载点</th>
                    <th>可用 / 总量</th>
                    <th>近期占用增长</th>
                    <th>预计耗尽</th>
                    {canManage && <th>占用归因</th>}
                  </tr>
                </thead>
                <tbody>
                  {rows.map((row) => (
                    <tr key={row.mount}>
                      <td>
                        <strong className="mount-path">{row.mount}</strong>
                        {row.source && <small className="mount-cell-detail">{row.source}</small>}
                        <span className={'status ' + mountStates[row.status].tone}>
                          <span />
                          {mountStates[row.status].name}
                        </span>
                      </td>
                      <td>
                        {bytes(row.availableBytes)} / {bytes(row.totalBytes)}
                        <small className="mount-cell-detail">
                          已用 {metricText(row.usedPercent, 'disk')}
                        </small>
                        <small className="mount-cell-detail">
                          采样 {formatTime(row.sampledAt)}
                        </small>
                      </td>
                      <td>
                        {growth(row)}
                        {row.growthSince !== null && (
                          <small className="mount-cell-detail">
                            自 {formatTime(row.growthSince)}
                          </small>
                        )}
                      </td>
                      <td>
                        {row.exhaustionAt != null
                          ? formatTime(row.exhaustionAt)
                          : forecasts[row.forecastReason]}
                      </td>
                      {canManage && (
                        <td>
                          <button
                            className="text-button"
                            type="button"
                            disabled={!!request.current}
                            onClick={() => void inspect({ mount: row.mount, scope: 'attribution' })}
                          >
                            完整归因
                          </button>
                          <button
                            type="button"
                            className="text-button"
                            disabled={!!request.current}
                            onClick={() => void inspect({ mount: row.mount, scope: 'directories' })}
                          >
                            分析登记目录
                          </button>
                        </td>
                      )}
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          ) : (
            <p className="mini-empty">
              {mount ? '最近采样中没有这个挂载点。' : '暂无挂载点采样。'}
            </p>
          )}
        </>
      )}
      {editing && data && (
        <CapacityPolicyEditor
          policy={data.policy}
          path={path}
          close={() => setEditing(false)}
          saved={resource.reload}
        />
      )}
      {reading && (
        <Modal title={'占用归因 · ' + reading.mount} wide onClose={closeReport}>
          {reading.report ? (
            <MountAttributionReport report={reading.report} />
          ) : (
            <div className="form-body">
              <ErrorBanner error={reading.error} />
              {!reading.error && (
                <p role="status">
                  {reading.scope === 'directories'
                    ? '正在只读核对已登记的目录…'
                    : '正在只读核对已登记的目录与镜像…'}
                </p>
              )}
            </div>
          )}
          <div className="modal-footer">
            {(reading.report || reading.error) && (
              <button
                type="button"
                className="button secondary"
                onClick={() => void inspect(reading)}
              >
                重新分析
              </button>
            )}
            <button type="button" className="button secondary" onClick={closeReport}>
              关闭
            </button>
          </div>
        </Modal>
      )}
    </section>
  );
}
