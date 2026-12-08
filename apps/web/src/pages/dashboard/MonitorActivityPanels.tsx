import { formatTime } from '../../api';
import { CardLink, Section } from '../../components';
import {
  monitorEventNames,
  monitorStatusNames,
  monitorStatusTone,
  type MonitorActivity,
  type MonitorIssue,
} from '../service-monitor/monitor-activity';
import { serviceMonitorPath, monitorEventPath } from '../service-monitor/service-monitor-route';
import './monitor-activity.css';

function LocationLink({ item }: { item: MonitorIssue & { id?: string } }) {
  const eventId = item.id ?? item.latestEventId;
  return (
    <div className="activity-location">
      <a
        className="text-link"
        href={
          '#' +
          (eventId
            ? monitorEventPath({ ...item, id: eventId })
            : serviceMonitorPath(item.monitorId, item.locationId))
        }
      >
        {item.monitorName}
      </a>
      <small>
        {item.projectName && item.projectName + ' · '}
        {item.serverName} · {item.type === 'SYSTEMD' ? 'systemd' : 'Docker'}
      </small>
    </div>
  );
}

export function MonitorActivityPanels({ data }: { data: MonitorActivity }) {
  return (
    <>
      <Section
        title="当前异常"
        subtitle={`已监控 ${data.monitoredLocations} 个部署位置 · ${data.issueCount} 个异常`}
        action={<CardLink href="/service-management">服务管理</CardLink>}
      >
        {data.issues.length ? (
          <ul className="dashboard-activity">
            {data.issues.map((item) => (
              <li key={item.locationId}>
                <LocationLink item={item} />
                <span className={'status ' + monitorStatusTone(item.status)}>
                  <span />
                  {monitorStatusNames[item.status]}
                </span>
                {item.message && <p>{item.message}</p>}
              </li>
            ))}
          </ul>
        ) : (
          <p className="mini-empty">
            {data.monitoredLocations ? '当前没有监控异常' : '尚未接入服务监控'}
          </p>
        )}
      </Section>
      <Section title="服务动态" action={<CardLink href="/notifications">站内通知</CardLink>}>
        {data.items.length ? (
          <ul className="dashboard-activity">
            {data.items.map((item) => (
              <li key={item.id}>
                <LocationLink item={item} />
                <time dateTime={new Date(item.createdAt).toISOString()}>
                  {formatTime(item.createdAt)}
                </time>
                <p>
                  <strong>{monitorEventNames[item.kind]}</strong>
                  {item.message && ' · ' + item.message}
                </p>
              </li>
            ))}
          </ul>
        ) : (
          <p className="mini-empty">暂无服务状态变化</p>
        )}
      </Section>
    </>
  );
}
