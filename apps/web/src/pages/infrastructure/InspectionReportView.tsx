import { useState } from 'react';
import { useResource } from '../../api';
import { Empty, ErrorBanner, Loading, RefreshButton } from '../../components';
import type { ServerGroup } from '../../models';
import { BaselineApproval } from './BaselineApproval';
import {
  comparisonPath,
  fieldNames,
  inspectionReference,
  inspectionStatuses,
  inspectionTime,
  inspectionsPath,
} from './configuration-inspections';
import type {
  ConfigurationBaseline,
  InspectionHost,
  InspectionReport,
  InspectionStatus,
  InspectionSummary,
} from './configuration-inspections';
import { serverResourceHref } from './server-resource-route';

function InspectionHostDetails({
  host,
  report,
  changesOnly,
}: {
  host: InspectionHost;
  report: InspectionSummary;
  changesOnly: boolean;
}) {
  const rows = host.fields.filter(
    (field) => !changesOnly || field.status !== 'EQUAL' || field.changed,
  );
  const differences = host.fields.filter((field) => field.status === 'DIFFERENT').length;
  const changes = host.fields.filter((field) => field.changed).length;
  return (
    <details className="inspection-host">
      <summary>
        <strong>{host.name}</strong>
        <span className={'inspection-status inspection-' + host.status.toLowerCase()}>
          {inspectionStatuses[host.status]}
        </span>
        <small>
          {differences} 项偏离 · {changes} 项变更
        </small>
      </summary>
      <div className="inspection-host-meta">
        <span>采样时间 {inspectionTime(host.sampledAt)}</span>
        <span>最近成功 {inspectionTime(host.lastSuccessfulAt)}</span>
        {host.reason ? (
          <span>{host.reason}</span>
        ) : (
          host.sampleStatus === 'UNAVAILABLE' && <span>本次无法采集</span>
        )}
        <a
          className="text-link"
          href={serverResourceHref({
            serverId: host.serverId,
            returnPath: comparisonPath(report.id),
          })}
        >
          服务器详情
        </a>
      </div>
      {rows.length ? (
        <div className="table-scroll">
          <table>
            <thead>
              <tr>
                <th>配置项</th>
                <th>{report.baselineVersion !== null ? '基线值' : '参考机值'}</th>
                <th>上次成功值</th>
                <th>本次值</th>
                <th>结果</th>
                <th>本轮偏离首次发现</th>
              </tr>
            </thead>
            <tbody>
              {rows.map((field) => (
                <tr key={field.key}>
                  <th scope="row">{fieldNames[field.key] ?? field.key}</th>
                  <td className="monitor-config-value">{field.expected ?? '未知'}</td>
                  <td className="monitor-config-value">{field.previous ?? '—'}</td>
                  <td className="monitor-config-value">{field.actual ?? '未知'}</td>
                  <td>
                    {{ EQUAL: '符合', DIFFERENT: '偏离', UNKNOWN: '未知' }[field.status]}
                    {field.changed && <small className="cell-sub">较上次变更</small>}
                  </td>
                  <td>{inspectionTime(field.firstDifferentAt)}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      ) : (
        <p className="monitor-note">没有差异、变更或未知项。</p>
      )}
    </details>
  );
}

export function InspectionReportView({
  report,
  baseline,
  canApprove,
  onSaved,
  refreshBaselines,
}: {
  report: InspectionReport;
  baseline?: ConfigurationBaseline;
  canApprove: boolean;
  onSaved: (baseline: ConfigurationBaseline) => void;
  refreshBaselines: () => void;
}) {
  const [filter, setFilter] = useState<InspectionStatus | ''>('');
  const [changesOnly, setChangesOnly] = useState(false);
  const [approve, setApprove] = useState(false);
  const [notice, setNotice] = useState('');
  const hosts = report.hosts.filter((host) => !filter || host.status === filter);
  const currentVersion = (baseline?.version ?? 0) === report.groupVersionAtSampling;
  const hasFacts = report.hosts.some((host) => host.fields.some((field) => field.actual !== null));

  return (
    <section className="inspection-section" aria-label="盘点报告">
      <div className="inspection-heading">
        <div>
          <h3>{report.groupName ?? '自选服务器'} · 盘点报告</h3>
          <p className="monitor-note">
            {inspectionTime(report.createdAt)} ·{' '}
            {report.source === 'SCHEDULED' ? '定时盘点' : '手动盘点'} ·{' '}
            {inspectionReference(report)}
          </p>
        </div>
        <div className="row-actions">
          <a
            className="button secondary small"
            href={'/api/v1' + inspectionsPath + '/' + encodeURIComponent(report.id) + '/export'}
            download
          >
            导出 JSON
          </a>
          {canApprove && currentVersion && report.groupId && hasFacts && (
            <button
              className="button secondary small"
              type="button"
              onClick={() => {
                setNotice('');
                setApprove(true);
              }}
            >
              {baseline ? '更新分组基线' : '建立分组基线'}
            </button>
          )}
        </div>
      </div>
      {canApprove && report.groupId && !currentVersion && !notice && (
        <p className="monitor-note">本次采样后分组基线已更新。再次更新前请重新盘点。</p>
      )}
      {notice && (
        <p className="monitor-note" role="status">
          {notice}
        </p>
      )}
      <div className="monitor-toolbar">
        <select
          aria-label="筛选对比结果"
          value={filter}
          onChange={(event) => setFilter(event.target.value as InspectionStatus | '')}
        >
          <option value="">全部服务器（{report.hosts.length}）</option>
          {(Object.keys(inspectionStatuses) as InspectionStatus[]).map((status) => (
            <option key={status} value={status}>
              {inspectionStatuses[status]}（{report.counts[status]}）
            </option>
          ))}
        </select>
        <span>
          符合 {report.counts.MATCH} · 偏离 {report.counts.DRIFT} · 未知 {report.counts.UNKNOWN}
        </span>
        <label className="checkbox-row">
          <input
            type="checkbox"
            checked={changesOnly}
            onChange={(event) => setChangesOnly(event.target.checked)}
          />
          仅显示差异、变更和未知项
        </label>
      </div>
      <div className="inspection-host-list">
        {hosts.map((host) => (
          <InspectionHostDetails
            key={host.serverId}
            host={host}
            report={report}
            changesOnly={changesOnly}
          />
        ))}
        {!hosts.length && <p className="monitor-note">当前筛选条件下没有服务器。</p>}
      </div>
      {approve && (
        <BaselineApproval
          report={report}
          baseline={baseline}
          onClose={() => setApprove(false)}
          onConflict={refreshBaselines}
          onSaved={(saved) => {
            onSaved(saved);
            setNotice(`已保存「${saved.groupName}」基线 v${saved.version}。`);
            setApprove(false);
          }}
        />
      )}
    </section>
  );
}

export function InspectionHistory({
  groups,
  initialGroupId,
}: {
  groups: ServerGroup[];
  initialGroupId?: string;
}) {
  const [groupId, setGroupId] = useState(initialGroupId ?? '');
  const [page, setPage] = useState(1);
  const params = new URLSearchParams({ page: String(page) });
  if (groupId) params.set('groupId', groupId);
  const history = useResource<{
    items: InspectionSummary[];
    page: number;
    pageSize: number;
    total: number;
  }>(inspectionsPath + '?' + params);
  const total = history.data?.total ?? 0;
  const pages = Math.max(1, Math.ceil(total / (history.data?.pageSize || 1)));
  return (
    <section className="inspection-section" aria-label="盘点记录">
      <div className="monitor-toolbar">
        <select
          aria-label="按分组筛选盘点记录"
          value={groupId}
          onChange={(event) => {
            setGroupId(event.target.value);
            setPage(1);
          }}
        >
          <option value="">全部盘点记录</option>
          {groups.map((group) => (
            <option key={group.id} value={group.id}>
              {group.name}
            </option>
          ))}
        </select>
        <RefreshButton onClick={() => void history.reload()} />
      </div>
      <ErrorBanner error={history.error} retry={history.reload} />
      {history.loading && <Loading />}
      {history.data &&
        (!history.data.items.length ? (
          <Empty title="暂无盘点记录" description="手动和定时盘点完成后，可在这里查看结果。" />
        ) : (
          <div className="table-scroll">
            <table>
              <thead>
                <tr>
                  <th>盘点时间</th>
                  <th>范围</th>
                  <th>参考来源</th>
                  <th>采样方式</th>
                  <th>符合 / 偏离 / 未知</th>
                </tr>
              </thead>
              <tbody>
                {history.data.items.map((item) => (
                  <tr key={item.id}>
                    <td>
                      <a className="text-link" href={'#' + comparisonPath(item.id)}>
                        {inspectionTime(item.createdAt)}
                      </a>
                    </td>
                    <td>{item.groupName ?? '自选服务器'}</td>
                    <td>{inspectionReference(item)}</td>
                    <td>{item.source === 'SCHEDULED' ? '定时' : '手动'}</td>
                    <td>
                      {item.counts.MATCH} / {item.counts.DRIFT} / {item.counts.UNKNOWN}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        ))}
      {pages > 1 && (
        <div className="monitor-toolbar">
          <button
            className="button secondary small"
            type="button"
            disabled={page <= 1}
            onClick={() => setPage(page - 1)}
          >
            上一页
          </button>
          <span>
            第 {page} / {pages} 页，共 {total} 次盘点
          </span>
          <button
            className="button secondary small"
            type="button"
            disabled={page >= pages}
            onClick={() => setPage(page + 1)}
          >
            下一页
          </button>
        </div>
      )}
    </section>
  );
}
