import { useEffect, useRef, useState } from 'react';
import type { FormEvent } from 'react';
import { InlineEditor } from '../../InlineEditor';
import { message, navigate, post, useResource } from '../../api';
import { Empty, ErrorBanner, Field, Loading } from '../../components';
import type { Server, ServerGroup } from '../../models';
import { GroupedTargetPicker } from '../operations/CompactTargetPicker';
import { ConfigFileWorkspace } from './ConfigFileWorkspace';
import { InspectionSchedule } from './BaselineApproval';
import { InspectionHistory, InspectionReportView } from './InspectionReportView';
import {
  comparisonPath,
  fieldNames,
  inspectionTime,
  inspectionsPath,
} from './configuration-inspections';
import type { ConfigurationBaseline, InspectionReport } from './configuration-inspections';
import './configuration-inspections.css';

function InspectionForm({
  servers,
  groups,
  baselines,
  initialGroupId,
  onComplete,
}: {
  servers: Server[];
  groups: ServerGroup[];
  baselines?: ConfigurationBaseline[];
  initialGroupId?: string;
  onComplete: (report: InspectionReport) => void;
}) {
  const [scope, setScope] = useState<'group' | 'servers'>(
    initialGroupId || groups.length ? 'group' : 'servers',
  );
  const [groupId, setGroupId] = useState(
    initialGroupId || (groups.length === 1 ? groups[0].id : ''),
  );
  const [serverIds, setServerIds] = useState<string[]>([]);
  const [reference, setReference] = useState('');
  const [fields, setFields] = useState(Object.keys(fieldNames));
  const [busy, setBusy] = useState(false);
  const active = useRef(true);
  useEffect(() => {
    active.current = true;
    return () => {
      active.current = false;
    };
  }, []);
  const [error, setError] = useState('');
  const group = groups.find((item) => item.id === groupId);
  const ids = new Set(scope === 'group' ? group?.serverIds : serverIds);
  const choices = servers.filter((server) => ids.has(server.id));
  const availableBaselines = (baselines ?? []).filter((b) => {
    if (scope === 'group') return b.groupId === groupId;
    const members = groups.find((g) => g.id === b.groupId)?.serverIds;
    return ids.size >= 2 && members && [...ids].every((id) => members.includes(id));
  });
  const options = [
    ...availableBaselines.map((b) => ({
      value: 'baseline/' + b.groupId,
      label: b.groupName + ' · 已确认基线 v' + b.version,
    })),
    ...choices.map((s) => ({ value: s.id, label: '参考机 · ' + s.name })),
  ];
  const activeReference = options.some((o) => o.value === reference)
    ? reference
    : (options[0]?.value ?? '');
  const baseline = availableBaselines.find((b) => 'baseline/' + b.groupId === activeReference);
  const usingBaseline = Boolean(baseline);
  const valid =
    ids.size >= (scope === 'group' ? 1 : 2) &&
    ids.size <= 100 &&
    (scope !== 'group' || baselines !== undefined) &&
    (usingBaseline || Boolean(activeReference && fields.length));

  async function inspect(event: FormEvent) {
    event.preventDefault();
    if (!valid || busy) return;
    setBusy(true);
    setError('');
    try {
      const report = await post<InspectionReport>(inspectionsPath, {
        ...(scope === 'group' ? { groupId } : { serverIds }),
        ...(baseline
          ? { groupId: baseline.groupId, expectedBaselineVersion: baseline.version }
          : { referenceServerId: activeReference, fields }),
      });
      if (active.current) onComplete(report);
    } catch (cause) {
      setError(message(cause));
    } finally {
      setBusy(false);
    }
  }

  return (
    <form className="inspection-section" onSubmit={inspect}>
      <div className="form-grid">
        <Field label="对比范围">
          <select
            aria-label="对比范围"
            value={scope}
            disabled={busy}
            onChange={(event) => {
              setScope(event.target.value as typeof scope);
              setReference('');
              setError('');
            }}
          >
            <option value="group">整组服务器</option>
            <option value="servers">自选多台服务器</option>
          </select>
        </Field>
        {scope === 'group' ? (
          <Field label="服务器分组">
            <select
              aria-label="服务器分组"
              value={groupId}
              disabled={busy}
              onChange={(event) => {
                setGroupId(event.target.value);
                setReference('');
                setError('');
              }}
            >
              <option value="">选择分组</option>
              {groups.map((item) => (
                <option key={item.id} value={item.id}>
                  {item.name}（{item.serverIds.length} 台）
                </option>
              ))}
            </select>
          </Field>
        ) : (
          <div className="field">
            <span>对比服务器</span>
            <GroupedTargetPicker
              servers={servers}
              groups={groups}
              selection={{ serverIds }}
              fixedServers
              maxServers={100}
              label="选择服务器"
              showCreateActions={false}
              disabled={busy}
              onChange={(selection) => {
                setServerIds(selection.serverIds ?? []);
                setError('');
              }}
            />
            <small>可跨组选择 2 至 100 台。</small>
          </div>
        )}
        {choices.length > 0 && (
          <Field label="对比依据">
            <select
              aria-label="对比依据"
              value={activeReference}
              disabled={busy || (scope === 'group' && !baselines)}
              onChange={(event) => setReference(event.target.value)}
            >
              {options.map((item) => (
                <option key={item.value} value={item.value}>
                  {item.label}
                </option>
              ))}
            </select>
          </Field>
        )}
      </div>
      {usingBaseline && baseline ? (
        <p className="monitor-note">
          跟踪 {baseline.fields.map((key) => fieldNames[key] ?? key).join('、')}。
          {baseline.intervalMinutes
            ? `每 ${baseline.intervalMinutes} 分钟自动盘点。`
            : (baseline.pausedReason ?? '仅手动盘点。')}
        </p>
      ) : (
        <fieldset className="inspection-fields">
          <legend>对比字段</legend>
          {Object.entries(fieldNames).map(([key, label]) => (
            <label className="checkbox-row inspection-field" key={key}>
              <input
                type="checkbox"
                checked={fields.includes(key)}
                disabled={busy}
                onChange={(event) =>
                  setFields(
                    event.target.checked ? [...fields, key] : fields.filter((item) => item !== key),
                  )
                }
              />
              {label}
            </label>
          ))}
        </fieldset>
      )}
      {scope === 'group' && group && !ids.size && (
        <p className="monitor-note">此分组暂无可盘点的服务器。</p>
      )}
      {scope === 'group' && ids.size > 100 && (
        <p className="monitor-note">单次最多盘点 100 台，请使用自选范围。</p>
      )}
      <ErrorBanner error={error} />
      <div className="monitor-toolbar">
        <button type="submit" className="button primary" disabled={!valid || busy}>
          {busy ? '正在采集配置…' : ids.size ? `盘点并对比 ${ids.size} 台` : '盘点并对比'}
        </button>
      </div>
    </form>
  );
}

function CurrentBaselines({
  baselines,
  canEdit,
  reload,
}: {
  baselines: ConfigurationBaseline[];
  canEdit: boolean;
  reload: () => void;
}) {
  const [editing, setEditing] = useState<ConfigurationBaseline>();
  if (!baselines.length)
    return <Empty title="暂无分组基线" description="完成整组盘点后，可以选择实测值建立基线。" />;
  return (
    <section className="inspection-host-list" aria-label="已确认基线">
      {baselines.map((baseline) => (
        <details key={baseline.groupId} className="inspection-host">
          <summary>
            <strong>{baseline.groupName}</strong>
            <span>v{baseline.version}</span>
            <small>
              {baseline.intervalMinutes
                ? `每 ${baseline.intervalMinutes} 分钟盘点`
                : (baseline.pausedReason ?? '手动盘点')}
            </small>
          </summary>
          <div className="inspection-host-meta">
            <span>确认时间 {inspectionTime(baseline.confirmedAt)}</span>
            <span>取值服务器 {baseline.referenceServerName}</span>
          </div>
          {canEdit && (
            <div className="inspection-host-meta">
              <button
                type="button"
                className="button secondary small"
                onClick={() => setEditing(baseline)}
              >
                设置盘点计划
              </button>
            </div>
          )}
          <div className="table-scroll">
            <table>
              <thead>
                <tr>
                  <th>跟踪字段</th>
                  <th>基准值</th>
                </tr>
              </thead>
              <tbody>
                {baseline.fields.map((key) => (
                  <tr key={key}>
                    <th scope="row">{fieldNames[key] ?? key}</th>
                    <td className="monitor-config-value">{baseline.values[key]}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        </details>
      ))}
      {editing && (
        <InspectionSchedule
          baseline={editing}
          onClose={() => setEditing(undefined)}
          onConflict={reload}
          onSaved={() => {
            setEditing(undefined);
            reload();
          }}
        />
      )}
    </section>
  );
}

export function ServerComparison({
  servers,
  groups,
  view,
  canCollect,
  initialGroupId,
  onClose,
}: {
  servers: Server[];
  groups: ServerGroup[];
  view: string;
  canCollect: boolean;
  initialGroupId?: string;
  onClose: () => void;
}) {
  const baselines = useResource<ConfigurationBaseline[]>(
    view === 'files' ? null : inspectionsPath + '/baselines',
  );
  const [completed, setCompleted] = useState<InspectionReport>();
  const mode =
    view === 'new' || view === 'files'
      ? canCollect
        ? view
        : 'history'
      : view === 'history' || view === 'baselines'
        ? view
        : 'report';
  const cached = mode === 'report' && completed?.id === view ? completed : undefined;
  const detail = useResource<InspectionReport>(
    mode === 'report' && !cached ? inspectionsPath + '/' + encodeURIComponent(view) : null,
  );
  const report = cached ?? (detail.data?.id === view ? detail.data : undefined);
  const tabs = [
    ...(canCollect
      ? [
          ['new', '发起对比'],
          ['files', '配置文件'],
        ]
      : []),
    ['history', '盘点记录'],
    ['baselines', '分组基线'],
  ];
  return (
    <InlineEditor title="服务器配置对比" onClose={onClose} wide>
      <div className="form-body">
        <nav className="resource-section-switcher" aria-label="配置对比">
          {tabs.map(([key, label]) => (
            <a
              key={key}
              href={'#' + comparisonPath(key)}
              aria-current={mode === key ? 'page' : undefined}
            >
              {label}
            </a>
          ))}
        </nav>
        {mode !== 'files' && <ErrorBanner error={baselines.error} retry={baselines.reload} />}
        {mode === 'files' && (
          <ConfigFileWorkspace servers={servers} groups={groups} initialGroupId={initialGroupId} />
        )}
        {mode === 'new' && (
          <InspectionForm
            servers={servers}
            groups={groups}
            baselines={baselines.data}
            initialGroupId={initialGroupId}
            onComplete={(result) => {
              setCompleted(result);
              navigate(comparisonPath(result.id));
            }}
          />
        )}
        {mode === 'history' && (
          <InspectionHistory groups={groups} initialGroupId={initialGroupId} />
        )}
        {mode === 'baselines' &&
          (baselines.data ? (
            <CurrentBaselines
              baselines={baselines.data}
              canEdit={canCollect}
              reload={() => void baselines.reload()}
            />
          ) : (
            baselines.loading && <Loading />
          ))}
        {mode === 'report' && (
          <>
            <ErrorBanner error={detail.error} retry={detail.reload} />
            {!report && detail.loading && <Loading />}
            {report && (
              <InspectionReportView
                key={report.id}
                report={report}
                baseline={baselines.data?.find((item) => item.groupId === report.groupId)}
                canApprove={
                  canCollect &&
                  !!baselines.data &&
                  !baselines.error &&
                  groups.some((group) => group.id === report.groupId)
                }
                refreshBaselines={() => void baselines.reload()}
                onSaved={() => void baselines.reload()}
              />
            )}
          </>
        )}
      </div>
    </InlineEditor>
  );
}
