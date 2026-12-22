import { useModule } from '../../modules';
import { EventChanges } from './EventChanges';
import { useState } from 'react';
import { formatTime, message, post, useResource } from '../../api';
import { ErrorBanner, Loading, Section } from '../../components';
import { executionFlowTaskPath } from '../execution-graph/graph-workbench-context';
import { monitorEventPath, serverServiceManagementPath } from './service-monitor-route';
import { monitorEventNames, type MonitorEvent } from './monitor-activity';

import { IncidentCollaboration } from './IncidentCollaboration';
interface Instance {
  id: string;
  name: string;
  associations: { locationId: string | null }[];
}
export function MonitorEventDetail({ event, canEdit }: { event: MonitorEvent; canEdit: boolean }) {
  const withOps = useModule('operations');
  const withDelivery = useModule('delivery');
  const inventory = useResource<{ items: Instance[]; errors: { message: string }[] }>(
    '/servers/' + encodeURIComponent(event.serverId) + '/runtime-services?type=' + event.type,
  );
  const instances = inventory.data?.items ?? [];
  const observed = event.instances ?? [];
  const candidates = instances.filter(
    (i) =>
      i.associations.some((a) => a.locationId === event.locationId) &&
      !observed.some((o) => o.id === i.id),
  );
  function link(i: Instance) {
    const href =
      serverServiceManagementPath(event.serverId, event.type, i.name) +
      '&' +
      new URLSearchParams({ instanceId: i.id, eventId: event.id });
    return (
      <a key={i.id} className="text-link" href={'#' + href}>
        {i.name}
      </a>
    );
  }
  return (
    <Section title={monitorEventNames[event.kind] + ' · ' + event.serverName} body="compact">
      <p>
        {formatTime(event.createdAt)} · {event.message}
      </p>
      <ErrorBanner
        error={inventory.error || inventory.data?.errors.map((e) => e.message).join('、')}
        retry={inventory.reload}
      />
      {inventory.loading ? (
        <Loading />
      ) : (
        inventory.data &&
        !inventory.data.errors.length && (
          <>
            {observed.map((o) => {
              const current = instances.find((i) => i.id === o.id);
              return (
                <p key={o.id}>
                  {current ? (
                    link(current)
                  ) : (
                    <span>
                      原实例已消失 · {o.name} <code>{o.id}</code>
                    </span>
                  )}
                </p>
              );
            })}
            {candidates.length > 0 && (
              <div className="workbench-actions">
                <span>当前匹配实例</span>
                {candidates.map(link)}
              </div>
            )}
            {!observed.length && !candidates.length && <p>该位置当前没有匹配实例</p>}
          </>
        )
      )}
      <IncidentCollaboration key={event.id} id={event.id} canEdit={canEdit} />
      {withOps && canEdit && (
        <a
          className="button secondary small"
          href={'#/operations/tasks?' + new URLSearchParams({ eventId: event.id })}
        >
          使用运维方案处置
        </a>
      )}
      {withDelivery && <EventChanges key={event.id} id={event.id} hostAllowed={canEdit} />}
      {(event.responses ?? []).map((r) => {
        const path =
          r.projectId && r.runId
            ? executionFlowTaskPath(r.projectId, r.runId)
            : r.taskId
              ? '/tasks/' + encodeURIComponent(r.taskId)
              : '';
        return (
          path && (
            <p key={path}>
              <a
                className="text-link"
                href={
                  '#' +
                  path +
                  (path.includes('?') ? '&' : '?') +
                  new URLSearchParams({ eventId: event.id })
                }
              >
                处置记录 · {r.planName}
              </a>
            </p>
          )
        );
      })}
    </Section>
  );
}

export function EventReturnLink({ executionId }: { executionId: string }) {
  const event = useResource<{ id: string; monitorId: string; locationId: string }>(
    '/service-monitor-responses/' + encodeURIComponent(executionId) + '/context',
  );
  const cases = useResource<{ id: string; monitorId: string; locationId: string }[]>(
    '/tasks/' + encodeURIComponent(executionId) + '/incidents',
  );
  return (
    <>
      {event.data && (
        <a className="back-link" href={'#' + monitorEventPath(event.data)}>
          返回告警位置
        </a>
      )}
      {cases.data
        ?.filter((c) => c.id !== event.data?.id)
        .map((c) => (
          <a key={c.id} href={'#' + monitorEventPath(c)}>
            返回关联故障
          </a>
        ))}{' '}
    </>
  );
}

export function DiscoveryIssues({ id, canEdit }: { id: string; canEdit: boolean }) {
  const path = '/service-monitors/' + encodeURIComponent(id) + '/discovery';
  const issues = useResource<
    { serverId: string; serverName: string; message: string; nextAt: number | null }[]
  >(path, 15000);
  const [error, setError] = useState(''),
    [busy, setBusy] = useState('');
  async function retry(serverId: string) {
    try {
      setBusy(serverId);
      setError('');
      await post(path + '/' + encodeURIComponent(serverId) + '/retry', {});
      await issues.reload();
    } catch (e) {
      setError(message(e));
    } finally {
      setBusy('');
    }
  }
  if (!issues.data?.length && !issues.error && !error) return null;
  return (
    <Section title="部署后接入监控" body="compact">
      <ErrorBanner error={error || issues.error} retry={issues.reload} />
      {issues.data?.map((issue) => (
        <div className="workbench-actions" key={issue.serverId}>
          <strong>{issue.serverName}</strong>
          <span>{issue.message}</span>
          {issue.nextAt && <small>下次尝试 {formatTime(issue.nextAt)}</small>}
          {canEdit && (
            <button
              className="button secondary small"
              disabled={!!busy}
              onClick={() => void retry(issue.serverId)}
            >
              重试接入
            </button>
          )}
        </div>
      ))}
    </Section>
  );
}
