import { navigate } from '../../api';
import { ErrorBanner, Field, Section } from '../../components';
import { runtimeLabels, selectorValue, type ServiceMonitorRecord } from './monitor-types';
import { RuntimeServiceList } from './RuntimeServiceList';
import { serviceInstancesPath } from './service-monitor-route';

export function RegisteredInstances({
  monitor,
  selected,
  canEdit,
}: {
  monitor: ServiceMonitorRecord;
  selected: string;
  canEdit: boolean;
}) {
  const location = selected
    ? monitor.locations.find((item) => item.id === selected)
    : monitor.locations.length === 1
      ? monitor.locations[0]
      : undefined;
  return (
    <>
      <Section title="实例管理" body="compact">
        <Field label="部署位置">
          <select
            value={location?.id ?? ''}
            onChange={(e) => navigate(serviceInstancesPath(monitor.id, e.target.value))}
          >
            <option value="" disabled>
              选择服务器和绑定目标
            </option>
            {monitor.locations.map((loc) => (
              <option key={loc.id} value={loc.id}>
                {loc.serverName} · {runtimeLabels[loc.type]} ·{' '}
                {selectorValue(loc.type, loc.selector, monitor.runtimeName)}
              </option>
            ))}
          </select>
        </Field>
        {!monitor.locations.length ? (
          <p className="mini-empty">暂无部署位置，请先配置服务绑定。</p>
        ) : selected && !location ? (
          <ErrorBanner error="该部署位置已失效，请重新选择。" />
        ) : (
          <p className="field-note">按当前绑定查询实际实例。启停仅作用于所选行，不改变监控开关。</p>
        )}
      </Section>
      {location && (
        <RuntimeServiceList
          key={[monitor.id, monitor.revision, location.id, location.serverId, location.type].join(
            '/',
          )}
          serverId={location.serverId}
          serverName={location.serverName}
          filters={{ type: location.type, q: '', status: '', monitoring: '', projectId: '' }}
          scope={{
            monitorId: monitor.id,
            revision: monitor.revision,
            name: monitor.name,
            locationId: location.id,
            projectId: monitor.projectId,
          }}
          canEdit={canEdit}
        />
      )}
    </>
  );
}
