import { useModule } from '../../modules';
import { useState, type FormEvent } from 'react';
import { ArrowLeft } from 'lucide-react';
import { api, message, navigate, post, refreshResourceLists, useResource } from '../../api';
import { ErrorBanner, Field, Form, PageHeader, Section } from '../../components';
import type { Project, ProjectDetail } from '../../models';
import { LocationFields } from './LocationFields';
import {
  instanceDisplayName,
  instanceLocation,
  type ServiceNameDraft,
  locationError,
  locationInput,
  type LocationInput,
  type ServiceMonitorRecord,
} from './monitor-types';
import { serverServiceManagementPath, serviceMonitorPath } from './service-monitor-route';

export function MonitorEditor({
  record,
  query,
}: {
  record?: ServiceMonitorRecord;
  query: URLSearchParams;
}) {
  const serverId = query.get('serverId');
  const type = query.get('type');
  const linked = useModule('delivery');
  const withLogs = useModule('logs');
  const instance = query.get('instance');
  const [projectId, setProjectId] = useState(record?.projectId ?? '');
  const [serviceId, setServiceId] = useState(record?.serviceId ?? '');
  const [serviceName, setServiceName] = useState<ServiceNameDraft>(() =>
    !record && serverId && instance
      ? {
          name: instanceDisplayName(type === 'SYSTEMD' ? 'SYSTEMD' : 'DOCKER', instance),
          suggestedBy: 0,
        }
      : { name: record?.name ?? '' },
  );
  const { name } = serviceName;
  const [locations, setLocations] = useState<LocationInput[]>(() => {
    const existing = record?.locations.map(locationInput) ?? [];
    if (!serverId || (record && !instance)) return existing;
    const location = instanceLocation(
      serverId,
      type === 'SYSTEMD' ? 'SYSTEMD' : 'DOCKER',
      instance || '',
    );
    if (!withLogs) location.logsEnabled = false;
    if (
      existing.some(
        (loc) =>
          loc.serverId === serverId &&
          loc.type === location.type &&
          JSON.stringify(loc.selector) === JSON.stringify(location.selector),
      )
    )
      return existing;
    return [...existing, location];
  });
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  const pickProject = linked && !record && !!projectId;
  const projects = useResource<Project[]>(linked && !record ? '/projects' : null);
  const project = useResource<ProjectDetail>(
    pickProject && projectId ? '/projects/' + encodeURIComponent(projectId) : null,
  );
  const selectedService =
    project.data?.id === projectId
      ? project.data.services.find((s) => s.id === serviceId)
      : undefined;
  const back = serverId
    ? serverServiceManagementPath(
        serverId,
        type === 'DOCKER' || type === 'SYSTEMD' ? type : undefined,
      )
    : serviceMonitorPath(record?.id);
  async function save(e: FormEvent<HTMLFormElement>) {
    e.preventDefault();
    if (busy) return;
    if (pickProject) {
      if (!selectedService) return;
      navigate(serviceMonitorPath(selectedService.id) + '/edit' + (query.size ? '?' + query : ''));
      return;
    }
    const invalid = !name.trim()
      ? '请输入服务名称。'
      : !record && !locations.length
        ? '请选择至少一个部署位置。'
        : locationError(locations);
    if (invalid) {
      setError(invalid);
      return;
    }
    setBusy(true);
    setError('');
    try {
      const body = { name: name.trim(), locations: locations.map(locationInput) };
      const saved = record
        ? await api<ServiceMonitorRecord>('/service-monitors/' + encodeURIComponent(record.id), {
            method: 'PATCH',
            body: JSON.stringify({ ...body, expectedRevision: record.revision }),
          })
        : await post<ServiceMonitorRecord>('/service-monitors', body);
      refreshResourceLists(
        '/service-monitors',
        ...(record?.projectId ? ['/projects/' + record.projectId] : []),
      );
      navigate(serverId ? back : serviceMonitorPath(saved.id));
    } catch (cause) {
      setError(message(cause));
    } finally {
      setBusy(false);
    }
  }
  return (
    <div className="workbench-stack monitor-workspace">
      <PageHeader
        title={record ? '编辑服务监控' : '接入服务'}
        description=""
        action={
          <a className="button secondary small" href={'#' + back}>
            <ArrowLeft size={16} />
            返回
          </a>
        }
      />
      <Section title={record?.name ?? '服务配置'} body="regular">
        <Form
          onSubmit={save}
          busy={busy}
          error={error}
          onCancel={() => navigate(back)}
          submitDisabled={pickProject && !selectedService}
          submit={pickProject ? '配置部署位置' : '保存'}
        >
          <fieldset className="monitor-editor-form" disabled={busy}>
            <div className="monitor-location-grid">
              {linked && !record && (
                <Field label="关联项目（可选）">
                  <select
                    value={projectId}
                    onChange={(e) => {
                      setProjectId(e.target.value);
                      setServiceId('');
                    }}
                  >
                    <option value="">无关联项目</option>
                    {projects.data?.map((p) => (
                      <option key={p.id} value={p.id}>
                        {p.name}
                      </option>
                    ))}
                  </select>
                </Field>
              )}
              {pickProject ? (
                <Field label="项目服务" required>
                  <select
                    value={serviceId}
                    required
                    disabled={!projectId || project.loading}
                    onChange={(e) => setServiceId(e.target.value)}
                  >
                    <option value="">选择项目服务</option>
                    {project.data?.id === projectId &&
                      project.data.services.map((s) => (
                        <option key={s.id} value={s.id}>
                          {s.name}
                        </option>
                      ))}
                  </select>
                </Field>
              ) : (
                <Field label="服务名称" required>
                  <input
                    required
                    maxLength={100}
                    value={name}
                    onChange={(e) => setServiceName({ name: e.target.value })}
                  />
                </Field>
              )}
            </div>
            <ErrorBanner
              error={projects.error || project.error}
              retry={projects.error ? projects.reload : project.reload}
            />
            {!pickProject && (
              <>
                {record?.projectId && (
                  <p>
                    {record.projectName} / {record.serviceName}
                    {record.runtimeName && (
                      <>
                        {' '}
                        · 运行名 <code>{record.runtimeName}</code>
                      </>
                    )}
                  </p>
                )}
                <LocationFields
                  locations={locations}
                  serviceName={serviceName}
                  onChange={(next, suggestion) => {
                    setLocations(next);
                    if (suggestion) setServiceName(suggestion);
                  }}
                  projectService={!!record?.projectId}
                  runtimeName={record?.runtimeName}
                  disabled={busy}
                />
              </>
            )}
          </fieldset>
        </Form>
      </Section>
    </div>
  );
}
