import { useModule } from '../../modules';
import { useState } from 'react';
import { api, message, refreshResourceLists } from '../../api';
import { ErrorBanner } from '../../components';
import { projectResourcePath } from '../projects/project-workspace-route';
import {
  instanceLocation,
  locationInput,
  type ServiceMonitorRecord,
  type RuntimeType,
} from './monitor-types';
import { serviceMonitorPath } from './service-monitor-route';

export interface RuntimeAssociation {
  binding?: string;
  monitorRevision?: number;
  candidate?: boolean;
  monitorId: string | null;
  monitorName: string | null;
  locationId: string | null;
  projectId: string | null;
  projectName: string | null;
  serviceId: string | null;
  serviceName: string | null;
  monitorEnabled: boolean;
}

export function RuntimeMonitorControls({
  association,
  serverId,
  name,
  type,
  canEdit,
  reload,
}: {
  association?: RuntimeAssociation;
  serverId: string;
  name: string;
  type: RuntimeType;
  canEdit: boolean;
  reload: () => Promise<void>;
}) {
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  const withLogs = useModule('logs');
  const id = association?.monitorId ?? association?.serviceId;
  const enabled = Boolean(association?.monitorEnabled);
  const params = new URLSearchParams({ serverId, type });
  if (!association?.locationId) params.set('instance', name);
  const settings = '#' + serviceMonitorPath(id ?? undefined) + (id ? '/edit?' : '/new?') + params;
  async function toggle() {
    if (!id || !association || !canEdit || busy) return;
    setBusy(true);
    setError('');
    try {
      const path = '/service-monitors/' + encodeURIComponent(id);
      const record = await api<ServiceMonitorRecord>(path);
      const locations = record.locations.map(locationInput);
      if (association.locationId) {
        const index = record.locations.findIndex((loc) => loc.id === association.locationId);
        if (index < 0) throw new Error('该部署位置已变更，请刷新清单。');
        const location = locations[index]!;
        location.monitorEnabled = !enabled;
        if (enabled) location.alertsEnabled = false;
      } else {
        const added = instanceLocation(serverId, type, name);
        if (!withLogs) added.logsEnabled = false;
        locations.push(added);
      }
      await api(path, {
        method: 'PATCH',
        body: JSON.stringify({ expectedRevision: record.revision, locations }),
      });
      refreshResourceLists(
        '/service-monitors',
        ...(record.projectId ? ['/projects/' + record.projectId] : []),
      );
      await reload();
    } catch (cause) {
      setError(message(cause));
    } finally {
      setBusy(false);
    }
  }
  return (
    <div className="runtime-association">
      {association?.candidate ? (
        <small>
          候选归属 · {association.projectName} / {association.serviceName}
        </small>
      ) : association?.projectId && association.serviceId ? (
        <a
          className="text-link"
          href={
            '#' +
            projectResourcePath(association.projectId, {
              resource: 'services',
              serviceId: association.serviceId,
            })
          }
        >
          {association.projectName} / {association.serviceName}
        </a>
      ) : (
        association?.monitorId && (
          <a
            className="text-link"
            href={
              '#' + serviceMonitorPath(association.monitorId, association.locationId ?? undefined)
            }
          >
            {association.monitorName}
          </a>
        )
      )}
      {canEdit ? (
        <div className="runtime-monitor-options">
          {id && (
            <label className="runtime-switch">
              <input
                type="checkbox"
                role="switch"
                checked={enabled}
                disabled={busy}
                aria-label={[
                  association?.monitorName ?? association?.serviceName,
                  name,
                  '部署位置状态监控',
                ]
                  .filter(Boolean)
                  .join(' · ')}
                onChange={() => void toggle()}
              />
              {association?.candidate ? '确认归属并监控' : '状态监控'}
            </label>
          )}
          <a href={settings} className="text-link">
            {id ? '设置' : '启用监控'}
          </a>
        </div>
      ) : (
        <small>{enabled ? '已启用监控' : '未启用监控'}</small>
      )}
      <ErrorBanner error={error} />
    </div>
  );
}
