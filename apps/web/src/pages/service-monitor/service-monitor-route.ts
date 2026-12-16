import type { RuntimeType } from './monitor-types';

export function serviceMonitorPath(serviceId?: string, locationId?: string) {
  const base = '/service-management';
  if (!serviceId) return base;
  const detail = base + '/' + encodeURIComponent(serviceId);
  return locationId ? detail + '?' + new URLSearchParams({ locationId }) : detail;
}

export function serverServiceManagementPath(serverId: string, type?: RuntimeType, q?: string) {
  const params = new URLSearchParams({ serverId });
  if (type) params.set('type', type);
  if (q) params.set('q', q);
  return serviceMonitorPath() + '?' + params;
}

export function monitorEventPath(event: { monitorId: string; locationId: string; id: string }) {
  return (
    serviceMonitorPath(event.monitorId, event.locationId) +
    '&' +
    new URLSearchParams({ eventId: event.id })
  );
}

export function serviceMonitorLogPath(serviceId: string, locationId?: string) {
  const query = new URLSearchParams({ panel: 'logs' });
  if (locationId) query.set('locationId', locationId);
  return serviceMonitorPath(serviceId) + '?' + query;
}

export function serviceInstancesPath(monitorId: string, locationId?: string) {
  const query = new URLSearchParams({ panel: 'instances' });
  if (locationId) query.set('locationId', locationId);
  return serviceMonitorPath(monitorId) + '?' + query;
}
