import { useState } from 'react';
import { message, post, useResource } from '../../../api';
import { ErrorBanner, Field, Loading } from '../../../components';
import { deliveryPath } from '../../delivery/delivery-route';
import { serverResourceHref } from '../../infrastructure/server-resource-route';
import './service-version-checks.css';

const statusLabels = {
  MATCH: '一致',
  DRIFT: '偏离',
  NO_EXPECTED: '没有预期版本',
  UNKNOWN: '无法核对',
};
type CheckStatus = keyof typeof statusLabels;
type StatusCounts = Record<CheckStatus, number>;
type Server = { serverId: string; serverName: string | null };
type Replica = {
  name: string;
  service: string;
  imageId: string | null;
  expectedImageId: string | null;
  platform: string | null;
  status: CheckStatus;
};
type Location = {
  scopeKey: string;
  location: string | null;
  expectedRecordId: string | null;
  releaseVersion: string | null;
  status: CheckStatus;
  reason: string;
  expected: string | null;
  actual: string | null;
  checkedAt: number;
  replicas?: Replica[];
  previous?: { actual: string; checkedAt: number } | null;
};
type ReportSummary = { id: string; createdAt: number; finishedAt: number; counts: StatusCounts };
type Report = ReportSummary & {
  environmentId: string;
  targets: (Server & { status: CheckStatus; locations: Location[] })[];
};
type Catalog = {
  environments: { id: string; name: string }[];
  environmentId: string | null;
  targets: Server[];
  reports: ReportSummary[];
  latest: Report | null;
};
type Scope = { projectId: string; serviceId: string; canCheck: boolean };
const checkTime = new Intl.DateTimeFormat('zh-CN', {
  dateStyle: 'short',
  timeStyle: 'medium',
  hour12: false,
});
function checkedTime(at: number) {
  return checkTime.format(new Date(at));
}

function LocationEvidence({
  location: row,
  recordHref,
}: {
  location: Location;
  recordHref?: string;
}) {
  const matchedServices = new Set(
    row.replicas?.filter((r) => r.status === 'MATCH').map((r) => r.service),
  );
  const mixed = row.replicas?.some((r) => r.status === 'DRIFT' && matchedServices.has(r.service));
  return (
    <div className="version-location">
      {row.location && <code className="version-location-address">{row.location}</code>}
      <dl className="version-evidence">
        <div>
          <dt>预期版本</dt>
          <dd>
            {row.releaseVersion && <code>{row.releaseVersion}</code>}
            {row.expected && <code>{row.expected}</code>}
            {!row.releaseVersion &&
              !row.expected &&
              (row.expectedRecordId ? '发布记录未提供版本证据' : '没有已激活的发布记录')}
            {recordHref && (
              <a className="text-link" href={recordHref}>
                来源发布
              </a>
            )}
          </dd>
        </div>
        <div>
          <dt>本次实测</dt>
          <dd>
            {row.actual ? <code>{row.actual}</code> : <span>未取得观测值</span>}
            <small>{checkedTime(row.checkedAt)}</small>
          </dd>
        </div>
        {row.previous && (
          <div>
            <dt>上次有效观测</dt>
            <dd>
              <code>{row.previous.actual}</code>
              <small>{checkedTime(row.previous.checkedAt)}</small>
            </dd>
          </div>
        )}
      </dl>
      <p className="version-location-result">
        <span className={'version-status ' + row.status}>{statusLabels[row.status]}</span>
        {row.reason && <span>{row.reason}</span>}
      </p>
      {!!row.replicas?.length && (
        <details className="version-replicas">
          <summary>
            {mixed && '副本版本混合 · '}查看 {row.replicas.length} 个副本
          </summary>
          <ul>
            {row.replicas.map((replica, index) => (
              <li key={index}>
                <strong>{[replica.service, replica.name].filter(Boolean).join(' · ')}</strong>
                <span className={'version-status ' + replica.status}>
                  {statusLabels[replica.status]}
                </span>
                {replica.platform && <small>{replica.platform}</small>}
                <div>
                  实际镜像 <code>{replica.imageId || '无不可变标识'}</code>
                </div>
                <div>
                  预期镜像 <code>{replica.expectedImageId || '无可比标识'}</code>
                </div>
              </li>
            ))}
          </ul>
        </details>
      )}
    </div>
  );
}

function ReportResults({
  report,
  projectId,
  serviceId,
}: {
  report: Report;
  projectId: string;
  serviceId: string;
}) {
  const [filter, setFilter] = useState<CheckStatus | 'ALL'>('ALL');
  const targets = report.targets.filter((target) => filter === 'ALL' || target.status === filter);
  return (
    <section className="version-results" aria-label="版本核对结果">
      <div className="version-filter" role="group" aria-label="按核对结果筛选">
        <button
          className="button secondary small"
          type="button"
          aria-pressed={filter === 'ALL'}
          onClick={() => setFilter('ALL')}
        >
          全部 {report.targets.length}
        </button>
        {(Object.keys(statusLabels) as CheckStatus[]).map((status) => (
          <button
            className="button secondary small"
            type="button"
            key={status}
            aria-pressed={filter === status}
            onClick={() => setFilter(status)}
          >
            {statusLabels[status]} {report.counts[status]}
          </button>
        ))}
      </div>
      {!targets.length && <p className="mini-empty">没有此结果的服务器。</p>}
      {targets.map((target) => (
        <article
          className="version-host"
          key={target.serverId}
          aria-label={target.serverName || target.serverId}
        >
          <div className="heading-actions">
            <a
              className="text-link"
              href={serverResourceHref({ serverId: target.serverId, projectId })}
            >
              {target.serverName || target.serverId}
            </a>
            <span className={'version-status ' + target.status}>{statusLabels[target.status]}</span>
          </div>
          {target.locations.map((row) => (
            <LocationEvidence
              key={row.scopeKey}
              location={row}
              recordHref={
                row.expectedRecordId
                  ? '#' +
                    deliveryPath(projectId, 'deployments', {
                      serviceId,
                      serverId: target.serverId,
                      recordId: row.expectedRecordId,
                      environmentId: report.environmentId,
                    })
                  : undefined
              }
            />
          ))}
        </article>
      ))}
    </section>
  );
}

function HistoricReport({
  path,
  projectId,
  serviceId,
}: {
  path: string;
  projectId: string;
  serviceId: string;
}) {
  const result = useResource<Report>(path);
  return (
    <>
      <ErrorBanner error={result.error} retry={result.reload} />
      {result.loading && <Loading />}
      {result.data && (
        <ReportResults report={result.data} projectId={projectId} serviceId={serviceId} />
      )}
    </>
  );
}

function EnvironmentChecks({
  projectId,
  serviceId,
  canCheck,
  environmentId,
  changeEnvironment,
}: Scope & { environmentId?: string; changeEnvironment: (id: string) => void }) {
  const base = `/projects/${projectId}/services/${serviceId}/version-checks`;
  const catalog = useResource<Catalog>(
    base + (environmentId ? '?environmentId=' + encodeURIComponent(environmentId) : ''),
  );
  const [chosen, setChosen] = useState<string[] | null>(null);
  const [choosing, setChoosing] = useState(false);
  const [historyId, setHistoryId] = useState('');
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  const data = catalog.data;
  const chosenIds = chosen && new Set(chosen);
  const selected =
    data?.targets.filter((s) => !chosenIds || chosenIds.has(s.serverId)).map((s) => s.serverId) ??
    [];
  async function run() {
    if (!canCheck || busy || !data?.environmentId || !selected.length || selected.length > 100)
      return;
    setBusy(true);
    setError('');
    try {
      const report = await post<Report>(base, {
        environmentId: data.environmentId,
        serverIds: selected,
      });
      setHistoryId('');
      const { id, createdAt, finishedAt, counts } = report;
      catalog.setData({
        ...data,
        latest: report,
        reports: [
          { id, createdAt, finishedAt, counts },
          ...data.reports.filter((r) => r.id !== id),
        ].slice(0, 20),
      });
    } catch (err) {
      setError(message(err));
    } finally {
      setBusy(false);
    }
  }
  return (
    <section className="version-checks" aria-label="实机版本核对">
      <ErrorBanner error={catalog.error} retry={catalog.reload} />
      {catalog.loading && <Loading />}
      {data && (
        <>
          {data.environments.length ? (
            <div className="version-toolbar">
              <Field label="部署环境">
                <select
                  value={data.environmentId ?? ''}
                  disabled={busy}
                  onChange={(e) => changeEnvironment(e.target.value)}
                >
                  {data.environments.map((env) => (
                    <option key={env.id} value={env.id}>
                      {env.name}
                    </option>
                  ))}
                </select>
              </Field>
              {canCheck && data.targets.length > 0 && (
                <button
                  className="button primary small"
                  type="button"
                  disabled={busy || !selected.length || selected.length > 100}
                  onClick={run}
                >
                  {busy ? '正在核对…' : `核对 ${selected.length} 台服务器`}
                </button>
              )}
            </div>
          ) : (
            <p className="mini-empty">暂无部署环境。</p>
          )}
          {canCheck && selected.length > 100 && (
            <p className="field-note">每次可核对 1–100 台服务器，请在部署目标中选择。</p>
          )}
          {canCheck && data.targets.length > 0 && (
            <details
              className="version-targets"
              onToggle={(e) => setChoosing(e.currentTarget.open)}
            >
              <summary>
                选择部署目标（{selected.length} / {data.targets.length} 台）
              </summary>
              <div className="row-actions">
                <button
                  type="button"
                  className="text-button"
                  disabled={busy || chosen === null}
                  onClick={() => setChosen(null)}
                >
                  全选
                </button>
                <button
                  type="button"
                  className="text-button"
                  disabled={busy || !selected.length}
                  onClick={() => setChosen([])}
                >
                  清空
                </button>
              </div>
              <div className="version-target-list">
                {choosing &&
                  data.targets.map((s) => (
                    <label className="checkbox-row" key={s.serverId}>
                      <input
                        type="checkbox"
                        disabled={busy}
                        checked={!chosenIds || chosenIds.has(s.serverId)}
                        onChange={(e) =>
                          setChosen(
                            e.target.checked
                              ? [...selected, s.serverId]
                              : selected.filter((id) => id !== s.serverId),
                          )
                        }
                      />
                      {s.serverName || s.serverId}
                    </label>
                  ))}
              </div>
            </details>
          )}
          {!!data.environmentId && !data.targets.length && (
            <p className="mini-empty">此环境尚无部署目标。</p>
          )}
          <ErrorBanner error={error} />
          {busy && (
            <p className="field-note" role="status">
              正在读取所选目标的实机版本…
            </p>
          )}
          {data.latest ? (
            <>
              <Field label="核对记录">
                <select
                  value={historyId || data.latest.id}
                  disabled={busy}
                  onChange={(e) =>
                    setHistoryId(e.target.value === data.latest?.id ? '' : e.target.value)
                  }
                >
                  {data.reports.map((report, index) => (
                    <option key={report.id} value={report.id}>
                      {index === 0 ? '最近一次 · ' : ''}
                      {checkedTime(report.finishedAt)} ·{' '}
                      {Object.values(report.counts).reduce((a, b) => a + b, 0)} 台
                    </option>
                  ))}
                </select>
              </Field>
              {historyId ? (
                <HistoricReport
                  key={historyId}
                  path={base + '/' + encodeURIComponent(historyId)}
                  projectId={projectId}
                  serviceId={serviceId}
                />
              ) : (
                <ReportResults
                  key={data.latest.id}
                  report={data.latest}
                  projectId={projectId}
                  serviceId={serviceId}
                />
              )}
            </>
          ) : (
            !!data.environmentId && <p className="mini-empty">此环境还没有实机核对记录。</p>
          )}
        </>
      )}
    </section>
  );
}

export function ServiceVersionChecks({
  preferredEnvironmentId,
  ...scope
}: Scope & { preferredEnvironmentId?: string }) {
  const [environmentId, setEnvironmentId] = useState(preferredEnvironmentId);
  return (
    <EnvironmentChecks
      key={environmentId ?? ''}
      {...scope}
      environmentId={environmentId}
      changeEnvironment={setEnvironmentId}
    />
  );
}
