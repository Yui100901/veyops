import { useState } from 'react';
import type { FormEvent } from 'react';
import { createPortal } from 'react-dom';
import { Activity } from 'lucide-react';
import { ApiError, api, formatTime, message, refreshResourceLists, useResource } from '../../api';
import { ErrorBanner, Field, Loading, Modal } from '../../components';
import type { Server } from '../../models';
import {
  certificateDays,
  probeCaption,
  probeCategories,
  probeStatusNames,
  type AddressProbeConfig,
  type AddressProbeSummary,
} from './address-probe-data';
import { AddressDiagnostics } from './AddressDiagnostics';
import './address-probe.css';

const configPath = (id: string) => '/service-addresses/' + encodeURIComponent(id) + '/probe';

function ProbeReading({ sample }: { sample: AddressProbeSummary }) {
  const days = certificateDays(sample);
  return (
    <dl className="probe-readings">
      <div>
        <dt>结果</dt>
        <dd>
          {probeStatusNames[sample.status]}
          {sample.category && ' · ' + probeCategories[sample.category]}
        </dd>
      </div>
      <div>
        <dt>探测位置</dt>
        <dd>{sample.locationName}</dd>
      </div>
      <div className="probe-wide">
        <dt>实际地址</dt>
        <dd>
          <code>{sample.url}</code>
        </dd>
      </div>
      <div>
        <dt>检查时间</dt>
        <dd>{formatTime(sample.checkedAt)}</dd>
      </div>
      <div>
        <dt>最近成功</dt>
        <dd>{formatTime(sample.lastSuccessAt)}</dd>
      </div>
      {sample.failureSince != null && (
        <div>
          <dt>异常开始</dt>
          <dd>{formatTime(sample.failureSince)}</dd>
        </div>
      )}
      {sample.httpStatus != null && (
        <div>
          <dt>HTTP 状态码</dt>
          <dd>{sample.httpStatus}</dd>
        </div>
      )}
      {sample.latencyMs != null && (
        <div>
          <dt>耗时</dt>
          <dd>{sample.latencyMs} ms</dd>
        </div>
      )}
      {sample.url.toLowerCase().startsWith('https:') && (
        <div className="probe-wide">
          <dt>证书有效期至</dt>
          <dd>
            {sample.certExpiresAt === null
              ? '尚未取得证书信息'
              : new Date(sample.certExpiresAt).toLocaleString('zh-CN')}
            {days !== null && (days <= 0 ? '（已到期）' : '（检查时剩余 ' + days + ' 天）')}
          </dd>
        </div>
      )}
    </dl>
  );
}

function ProbeHistory({ addressId }: { addressId: string }) {
  const [page, setPage] = useState(1);
  const result = useResource<{
    items: AddressProbeSummary[];
    total: number;
    page: number;
    pageSize: number;
  }>(configPath(addressId) + '/history?page=' + page);
  const data = result.data?.page === page ? result.data : undefined;
  return (
    <section aria-label="探测记录">
      <ErrorBanner error={result.error} retry={result.reload} />
      {result.loading && <Loading />}
      {data && (
        <>
          {!data.items.length ? (
            <p className="muted">暂无探测记录</p>
          ) : (
            <div className="probe-history">
              {data.items.map((sample) => (
                <details key={sample.revision + '/' + sample.checkedAt}>
                  <summary>
                    <strong>{formatTime(sample.checkedAt)}</strong>
                    <span>{sample.locationName}</span>
                    <span>{probeCaption(sample)}</span>
                    <small>配置 v{sample.revision}</small>
                  </summary>
                  <ProbeReading sample={sample} />
                </details>
              ))}
            </div>
          )}
        </>
      )}
      {(page > 1 || (data && data.total > data.pageSize)) && (
        <div className="probe-pagination">
          <button
            type="button"
            className="button secondary small"
            disabled={!data || page <= 1}
            onClick={() => setPage(page - 1)}
          >
            上一页
          </button>
          <span>
            第 {page} 页{data ? ' / 共 ' + Math.ceil(data.total / data.pageSize) + ' 页' : ''}
          </span>
          <button
            type="button"
            className="button secondary small"
            disabled={!data || page * data.pageSize >= data.total}
            onClick={() => setPage(page + 1)}
          >
            下一页
          </button>
        </div>
      )}
    </section>
  );
}

function ProbeSettings({
  config,
  onSaved,
  onConflict,
  setBusy,
  busy,
}: {
  config: AddressProbeConfig;
  onSaved: (next: AddressProbeConfig) => void;
  onConflict: () => void;
  setBusy: (busy: boolean) => void;
  busy: boolean;
}) {
  const [enabled, setEnabled] = useState(config.enabled);
  const [serverId, setServerId] = useState(config.serverId ?? '');
  const [interval, setInterval] = useState(String(config.intervalSeconds));
  const [failures, setFailures] = useState(String(config.failureThreshold));
  const [warningDays, setWarningDays] = useState(String(config.certificateWarningDays));
  const [error, setError] = useState('');
  const [conflict, setConflict] = useState(false);
  const servers = useResource<(Server & { active: boolean })[]>(enabled ? '/servers' : null);
  const eligible = servers.data?.filter((s) => s.active && s.automaticExecutionEnabled) ?? [];
  const unavailable = !!serverId && !!servers.data && !eligible.some((s) => s.id === serverId);
  async function save(event: FormEvent) {
    event.preventDefault();
    event.stopPropagation();
    if (busy || conflict || (enabled && unavailable)) return;
    setBusy(true);
    setError('');
    try {
      onSaved(
        await api<AddressProbeConfig>(configPath(config.addressId), {
          method: 'PATCH',
          body: JSON.stringify({
            expectedRevision: config.revision,
            expectedUrl: config.url,
            enabled,
            serverId: enabled ? serverId || null : config.serverId,
            intervalSeconds: enabled ? Number(interval) : config.intervalSeconds,
            failureThreshold: enabled ? Number(failures) : config.failureThreshold,
            certificateWarningDays: enabled ? Number(warningDays) : config.certificateWarningDays,
          }),
        }),
      );
    } catch (cause) {
      setError(message(cause));
      if (cause instanceof ApiError && cause.status === 409) setConflict(true);
    } finally {
      setBusy(false);
    }
  }
  return (
    <form className="probe-settings" onSubmit={save}>
      <p className="probe-config-url">
        <span>检查地址</span>
        <code>{config.url}</code>
      </p>
      <label className="checkbox-row">
        <input
          type="checkbox"
          checked={enabled}
          disabled={busy}
          onChange={(e) => setEnabled(e.target.checked)}
        />
        启用周期探测
      </label>
      <fieldset disabled={!enabled || busy}>
        <Field label="探测位置" hint="远端位置需要已启用自动执行的服务器。">
          <select value={serverId} onChange={(e) => setServerId(e.target.value)}>
            <option value="">管理端</option>
            {serverId && !eligible.some((s) => s.id === serverId) && (
              <option value={serverId}>
                {config.locationName}
                {unavailable ? '（当前不可用）' : ''}
              </option>
            )}
            {eligible.map((s) => (
              <option key={s.id} value={s.id}>
                {s.name}
              </option>
            ))}
          </select>
        </Field>
        <Field label="检查间隔（秒）">
          <input
            type="number"
            min={30}
            max={86400}
            step={1}
            required
            value={interval}
            onChange={(e) => setInterval(e.target.value)}
          />
        </Field>
        <Field label="连续失败通知次数">
          <input
            type="number"
            min={1}
            max={20}
            step={1}
            required
            value={failures}
            onChange={(e) => setFailures(e.target.value)}
          />
        </Field>
        {config.url.toLowerCase().startsWith('https:') && (
          <Field label="证书提前提醒（天）">
            <input
              type="number"
              min={1}
              max={365}
              step={1}
              required
              value={warningDays}
              onChange={(e) => setWarningDays(e.target.value)}
            />
          </Field>
        )}
      </fieldset>
      <ErrorBanner error={enabled ? servers.error : ''} retry={servers.reload} />
      {enabled && unavailable && <p className="field-note">请选择可用位置，或关闭周期探测。</p>}
      <ErrorBanner error={error} />
      <div className="probe-actions">
        {conflict && (
          <button type="button" className="button secondary small" onClick={onConflict}>
            载入最新设置
          </button>
        )}
        <button
          className="button primary small"
          disabled={busy || conflict || (enabled && (unavailable || (!!serverId && !servers.data)))}
        >
          {busy ? '保存中…' : '保存探测设置'}
        </button>
      </div>
    </form>
  );
}

type ProbePane = 'diagnostics' | 'overview' | 'history' | 'settings';

export function AddressProbeDialog({
  addressId,
  name,
  canEdit = false,
  initialPane = 'overview',
  onSaved,
  projectId,
  onClose,
}: {
  addressId: string;
  name?: string;
  canEdit?: boolean;
  initialPane?: ProbePane;
  onSaved?: (summary: AddressProbeSummary | null) => void;
  projectId?: string;
  onClose: () => void;
}) {
  const [pane, setPane] = useState<ProbePane>(initialPane);
  const [busy, setBusy] = useState(false);
  const [notice, setNotice] = useState('');
  const resource = useResource<AddressProbeConfig>(
    configPath(addressId),
    pane === 'overview' ? 15000 : 0,
  );
  const config = resource.data?.addressId === addressId ? resource.data : undefined;
  const tabs = [
    ['overview', '当前状态'],
    ['history', '历史记录'],
    ['diagnostics', '多位置诊断'],
  ] as [ProbePane, string][];
  const save = (next: AddressProbeConfig) => {
    resource.setData(next);
    onSaved?.(next.summary);
    setNotice(next.enabled ? '探测设置已保存。' : '已暂停周期探测，历史记录仍可查看。');
    setPane('overview');
    refreshResourceLists(
      '/project-catalog',
      '/portal',
      '/service-portal',
      ...(projectId ? ['/projects/' + projectId] : []),
    );
  };
  return createPortal(
    <Modal title={name ? name + ' · 地址探测' : '地址探测'} onClose={onClose} busy={busy} wide>
      <div className="form-body probe-body">
        {pane !== 'settings' && (
          <div className="workbench-tabs" aria-label="地址探测视图">
            {tabs.map(([key, label]) => (
              <button
                type="button"
                key={key}
                className={pane === key ? 'active' : ''}
                aria-pressed={pane === key}
                disabled={busy}
                onClick={() => {
                  setPane(key);
                  setNotice('');
                }}
              >
                {label}
              </button>
            ))}
          </div>
        )}
        {notice && (
          <p className="field-note" role="status">
            {notice}
          </p>
        )}
        <ErrorBanner error={resource.error} retry={resource.reload} />
        {resource.loading && <Loading />}
        {config &&
          pane === 'overview' &&
          (config.summary ? (
            <ProbeReading sample={config.summary} />
          ) : (
            <>
              <p className="field-note">
                {config.enabled ? '等待首次检查' : '此地址未启用周期探测'}
              </p>
              <p className="probe-config-url">
                <span>{config.locationName}</span>
                <code>{config.url}</code>
              </p>
            </>
          ))}
        {pane === 'diagnostics' && config && (
          <AddressDiagnostics config={config} canEdit={canEdit} />
        )}
        {pane === 'history' && config && <ProbeHistory addressId={addressId} />}
        {pane === 'settings' && canEdit && config && (
          <ProbeSettings
            key={JSON.stringify([config.addressId, config.revision, config.url])}
            config={config}
            onSaved={save}
            setBusy={setBusy}
            busy={busy}
            onConflict={() => {
              void resource.reload();
            }}
          />
        )}
      </div>
    </Modal>,
    document.body,
  );
}

export function AddressProbeActions({
  addressId,
  name,
  probe,
  canEdit = false,
  projectId,
  disabled = false,
  onSaved,
}: {
  addressId: string;
  name: string;
  probe?: AddressProbeSummary | null;
  canEdit?: boolean;
  projectId?: string;
  disabled?: boolean;
  onSaved?: (summary: AddressProbeSummary | null) => void;
}) {
  const [openedPane, setOpenedPane] = useState<ProbePane | null>(null);
  const days = probe ? certificateDays(probe) : null;
  const tone =
    probe?.status === 'UP' && days !== null && days <= probe.certificateWarningDays
      ? 'warning'
      : (probe?.status ?? 'off').toLowerCase();
  const reason = disabled
    ? '请先保存地址变更。'
    : !canEdit
      ? '只读，无法修改探测设置。'
      : undefined;
  const caption = probe ? probeCaption(probe) : '未启用';
  return (
    <>
      <button
        type="button"
        className="probe-badge"
        aria-label={name + '，探测设置'}
        title={reason}
        disabled={!!reason}
        onClick={() => setOpenedPane('settings')}
      >
        探测设置{!canEdit && <small>只读</small>}
      </button>
      <button
        type="button"
        className={'probe-badge probe-' + tone}
        disabled={disabled}
        aria-label={name + '，探测状态：' + caption}
        title={
          probe ? probe.locationName + ' · ' + formatTime(probe.checkedAt) : '查看状态与历史记录'
        }
        onClick={() => setOpenedPane('overview')}
      >
        <Activity size={13} aria-hidden="true" />
        {caption}
      </button>
      {canEdit && (
        <button
          type="button"
          className="probe-badge"
          aria-label={name + '，从不同位置诊断'}
          disabled={disabled}
          onClick={() => setOpenedPane('diagnostics')}
        >
          多位置诊断
        </button>
      )}
      {disabled && <small className="field-note">{reason}</small>}
      {openedPane && (
        <AddressProbeDialog
          key={addressId}
          addressId={addressId}
          name={name}
          canEdit={canEdit}
          initialPane={openedPane}
          projectId={projectId}
          onSaved={onSaved}
          onClose={() => setOpenedPane(null)}
        />
      )}
    </>
  );
}
