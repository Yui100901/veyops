export function serviceMonitorPath(serviceId?: string, locationId?: string) {
  const base = '/service-monitor';
  if (!serviceId) return base;
  const detail = base + '/' + encodeURIComponent(serviceId);
  return locationId ? detail + '?' + new URLSearchParams({ locationId }) : detail;
}

export function serviceMonitorLogPath(serviceId: string, locationId?: string) {
  const query = new URLSearchParams({ panel: 'logs' });
  if (locationId) query.set('locationId', locationId);
  return serviceMonitorPath(serviceId) + '?' + query;
}
