import { useEffect, useState } from 'react';
import { post, useResource, message, formatTime } from '../../api';
import { ErrorBanner } from '../../components';
import type { Server } from '../../models';
import { probeCategories, type AddressProbeConfig } from './address-probe-data';

type Phase = 'DNS' | 'TCP' | 'TLS' | 'HTTP';
interface Report {
  id: string;
  url: string;
  revision: number;
  createdAt: number;
  locations: {
    id: string;
    name: string;
    checkedAt: number | null;
    interrupted: boolean;
    discarded?: boolean;
    result: null | {
      category: keyof typeof probeCategories;
      addresses: string[];
      connectedIp: string | null;
      stage: Phase | null;
      durations: Partial<Record<Phase, number>>;
      httpStatus: number | null;
    };
  }[];
}
export function AddressDiagnostics({
  config,
  canEdit,
}: {
  config: AddressProbeConfig;
  canEdit: boolean;
}) {
  const [page, setPage] = useState(1),
    [manager, setManager] = useState(true),
    [ids, setIds] = useState<string[]>([]);
  const [busy, setBusy] = useState(false),
    [error, setError] = useState(''),
    [poll, setPoll] = useState(false);
  const servers = useResource<Server[]>(canEdit ? '/servers' : null);
  const path = '/service-addresses/' + config.addressId + '/probe/diagnostics';
  const reports = useResource<Report[]>(path + '?page=' + page, poll ? 1500 : 0);
  const pending = reports.data?.some((r) =>
    r.locations.some((l) => !l.result && !l.interrupted && !l.discarded),
  );
  useEffect(() => {
    if (reports.data) setPoll(!!pending);
  }, [reports.data, pending]);
  async function start() {
    setBusy(true);
    setError('');
    try {
      await post(path, { manager, serverIds: ids, url: config.url, revision: config.revision });
      setPage(1);
      await reports.reload();
      setPoll(true);
    } catch (e) {
      setError(message(e));
    } finally {
      setBusy(false);
    }
  }
  return (
    <section>
      {canEdit && (
        <fieldset disabled={busy}>
          <legend>选择诊断位置</legend>
          <label className="checkbox-row">
            <input
              type="checkbox"
              checked={manager}
              onChange={(e) => setManager(e.target.checked)}
            />
            管理端
          </label>
          {servers.data
            ?.filter((s) => s.automaticExecutionEnabled)
            .map((s) => (
              <label className="checkbox-row" key={s.id}>
                <input
                  type="checkbox"
                  checked={ids.includes(s.id)}
                  disabled={!ids.includes(s.id) && ids.length >= 16}
                  onChange={(e) =>
                    setIds(e.target.checked ? [...ids, s.id] : ids.filter((id) => id !== s.id))
                  }
                />
                {s.name}
              </label>
            ))}
          <button
            type="button"
            className="button primary small"
            disabled={busy || (!manager && !ids.length)}
            onClick={() => void start()}
          >
            确认诊断
          </button>
        </fieldset>
      )}
      <ErrorBanner error={error || reports.error || servers.error} />
      {reports.data?.map((report) => (
        <details key={report.id} open={report === reports.data?.[0]}>
          <summary>
            {formatTime(report.createdAt)} · {report.locations.length} 个位置
          </summary>
          <p>
            {report.url} · v{report.revision}
          </p>
          <div className="table-scroll">
            <table>
              <thead>
                <tr>
                  {['位置', 'DNS', 'TCP', 'TLS', 'HTTP', '结果', '观测时间'].map((n) => (
                    <th key={n}>{n}</th>
                  ))}
                </tr>
              </thead>
              <tbody>
                {report.locations.map((l) => (
                  <tr key={l.id}>
                    <td>{l.name}</td>
                    {(['DNS', 'TCP', 'TLS', 'HTTP'] as const).map((k) => {
                      const r = l.result,
                        host = new URL(report.url).hostname;
                      const skip =
                        (k === 'DNS' && (/^[\d.]+$/.test(host) || host.startsWith('['))) ||
                        (k === 'TLS' && report.url.startsWith('http:'));
                      const val =
                        k === 'DNS'
                          ? r?.addresses.join(', ')
                          : k === 'TCP'
                            ? r?.connectedIp
                            : k === 'HTTP'
                              ? r?.httpStatus
                              : null;
                      return (
                        <td key={k}>
                          {skip
                            ? '不适用'
                            : !r
                              ? '—'
                              : r.durations[k] == null
                                ? '未执行'
                                : [val, r.durations[k] + ' ms', r.stage === k ? '失败' : '']
                                    .filter(Boolean)
                                    .join(' · ')}
                        </td>
                      );
                    })}
                    <td>
                      {l.discarded
                        ? '地址已更新，已忽略旧回执'
                        : l.result
                          ? probeCategories[l.result.category]
                          : l.interrupted
                            ? '诊断中断'
                            : '等待结果'}
                    </td>
                    <td>{formatTime(l.checkedAt)}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        </details>
      ))}
      {!reports.data?.length && <p>暂无诊断报告</p>}
      {(page > 1 || reports.data?.length === 10) && (
        <div className="row-actions">
          <button type="button" disabled={page === 1} onClick={() => setPage(page - 1)}>
            上一页
          </button>
          <button
            type="button"
            disabled={reports.data?.length !== 10}
            onClick={() => setPage(page + 1)}
          >
            下一页
          </button>
        </div>
      )}
    </section>
  );
}
