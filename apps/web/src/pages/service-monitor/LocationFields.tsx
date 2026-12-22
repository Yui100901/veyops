import { useModule } from '../../modules';
import { useRef, useState } from 'react';
import { RuntimePicker } from './RuntimePicker';
import { Plus } from 'lucide-react';
import { DeleteIconButton, ErrorBanner, Field } from '../../components';
import { ResourceCreateLink } from '../../ResourceCreateLink';
import { refreshResourceLists } from '../../api';
import { ServerSelect, useBatchTargetResources } from '../operations/CompactTargetPicker';
import {
  instanceDisplayName,
  instanceLocation,
  type ServiceNameDraft,
  runtimeLabels,
  selectorLabels,
  type LocationInput,
  type MonitorSelector,
  type RuntimeType,
} from './monitor-types';
import './service-monitor.css';

function initialSelector(kind: MonitorSelector['kind']): MonitorSelector {
  switch (kind) {
    case 'CONTAINER_NAME':
      return { kind, name: '' };
    case 'COMPOSE_SERVICE':
      return { kind, project: '', service: '' };
    case 'SYSTEMD_UNIT':
      return { kind, unit: '' };
    default:
      return { kind };
  }
}

export function LocationFields({
  locations,
  serviceName,
  onChange,
  projectService,
  runtimeName,
  disabled,
  showCreateActions = true,
}: {
  locations: LocationInput[];
  serviceName?: ServiceNameDraft;
  onChange: (next: LocationInput[], suggestion?: ServiceNameDraft) => void;
  projectService: boolean;
  runtimeName?: string | null;
  disabled?: boolean;
  showCreateActions?: boolean;
}) {
  const withLogs = useModule('logs');
  const { servers, groups } = useBatchTargetResources(locations.length > 0);
  // Opening an existing service must not start an SSH query on every saved host.
  const nextKey = useRef(locations.length);
  const [pickers, setPickers] = useState(() =>
    locations.map((loc, key) => ({
      key,
      open:
        !!loc.serverId &&
        ((loc.selector.kind === 'CONTAINER_NAME' && !loc.selector.name) ||
          (loc.selector.kind === 'SYSTEMD_UNIT' && !loc.selector.unit)),
    })),
  );
  function showPicker(index: number, open: boolean) {
    setPickers((rows) => rows.map((row, i) => (i === index ? { ...row, open } : row)));
  }
  function update(index: number, changes: Partial<LocationInput>, suggestion?: ServiceNameDraft) {
    onChange(
      locations.map((row, i) => (i === index ? { ...row, ...changes } : row)),
      suggestion,
    );
  }
  return (
    <fieldset className="monitor-location-fields" disabled={disabled}>
      <legend>部署位置</legend>
      <ErrorBanner
        error={servers.error || groups.error}
        retry={servers.error ? servers.reload : groups.reload}
      />
      {locations.map((loc, index) => {
        const selector = loc.selector;
        const selectorOptions: MonitorSelector['kind'][] =
          loc.type === 'SYSTEMD' ? ['SYSTEMD_UNIT'] : ['CONTAINER_NAME', 'COMPOSE_SERVICE'];
        if (projectService) selectorOptions.unshift('RUNTIME_NAME');
        return (
          <div key={pickers[index].key} className="monitor-location-editor">
            <div className="monitor-location-fields-main">
              <div className="monitor-location-grid">
                <Field label="服务器" required>
                  <ServerSelect
                    servers={servers.data ?? []}
                    groups={groups.data ?? []}
                    value={loc.serverId}
                    required
                    onChange={(e) => {
                      const serverId = e.target.value;
                      update(index, { serverId, selector: initialSelector(selector.kind) });
                      showPicker(index, !!serverId);
                    }}
                  />
                </Field>
                <Field label="部署方式">
                  <select
                    value={loc.type}
                    onChange={(e) => {
                      const type = e.target.value as RuntimeType;
                      update(index, {
                        type,
                        selector: initialSelector(
                          projectService && selector.kind === 'RUNTIME_NAME'
                            ? 'RUNTIME_NAME'
                            : type === 'SYSTEMD'
                              ? 'SYSTEMD_UNIT'
                              : 'CONTAINER_NAME',
                        ),
                      });
                    }}
                  >
                    {Object.entries(runtimeLabels).map(([key, label]) => (
                      <option key={key} value={key}>
                        {label}
                      </option>
                    ))}
                  </select>
                </Field>
                <Field label="匹配方式">
                  <select
                    value={selector.kind}
                    onChange={(e) =>
                      update(index, {
                        selector: initialSelector(e.target.value as MonitorSelector['kind']),
                      })
                    }
                  >
                    {selectorOptions.map((kind) => (
                      <option key={kind} value={kind}>
                        {selectorLabels[kind]}
                      </option>
                    ))}
                  </select>
                </Field>
                {selector.kind === 'CONTAINER_NAME' && (
                  <Field label="容器名" required>
                    <input
                      required
                      maxLength={163}
                      value={selector.name}
                      onChange={(e) =>
                        update(index, { selector: { ...selector, name: e.target.value } })
                      }
                    />
                  </Field>
                )}
                {selector.kind === 'COMPOSE_SERVICE' && (
                  <>
                    <Field label="Compose 项目" required>
                      <input
                        required
                        maxLength={163}
                        value={selector.project}
                        onChange={(e) =>
                          update(index, { selector: { ...selector, project: e.target.value } })
                        }
                      />
                    </Field>
                    <Field label="Compose 服务名" required>
                      <input
                        required
                        maxLength={163}
                        value={selector.service}
                        onChange={(e) =>
                          update(index, { selector: { ...selector, service: e.target.value } })
                        }
                      />
                    </Field>
                  </>
                )}
                {selector.kind === 'SYSTEMD_UNIT' && (
                  <Field label="单元名" required>
                    <input
                      required
                      maxLength={255}
                      value={selector.unit}
                      placeholder="nginx.service"
                      onChange={(e) =>
                        update(index, { selector: { ...selector, unit: e.target.value } })
                      }
                    />
                  </Field>
                )}
              </div>
              {selector.kind === 'RUNTIME_NAME' && (
                <small className="field-note">
                  {loc.type === 'SYSTEMD'
                    ? '匹配 systemd 单元 '
                    : '匹配同名容器或带 io.veyops.service 标签的容器 '}
                  <code>
                    {runtimeName || '$VEYOPS_SERVICE_RUNTIME_NAME'}
                    {loc.type === 'SYSTEMD' ? '.service' : ''}
                  </code>
                </small>
              )}
              {loc.serverId && (
                <>
                  <div className="workbench-actions">
                    <button
                      type="button"
                      className="button secondary small"
                      aria-expanded={pickers[index].open}
                      onClick={() => showPicker(index, !pickers[index].open)}
                    >
                      {pickers[index].open ? '收起列表，手动填写' : '选择已有实例'}
                    </button>
                  </div>
                  {pickers[index].open && (
                    <RuntimePicker
                      key={loc.serverId}
                      serverId={loc.serverId}
                      onSelect={(item) => {
                        const { type, selector } = instanceLocation(
                          loc.serverId,
                          item.type,
                          item.name,
                        );
                        const key = pickers[index].key;
                        const suggestion =
                          serviceName &&
                          (!serviceName.name.trim() || serviceName.suggestedBy === key)
                            ? { name: instanceDisplayName(type, item.name), suggestedBy: key }
                            : undefined;
                        update(index, { type, selector }, suggestion);
                        showPicker(index, false);
                      }}
                    />
                  )}
                </>
              )}
              <div className="monitor-switches">
                {withLogs && (
                  <label>
                    <input
                      type="checkbox"
                      checked={loc.logsEnabled}
                      onChange={(e) => update(index, { logsEnabled: e.target.checked })}
                    />
                    采集日志
                  </label>
                )}
                <label>
                  <input
                    type="checkbox"
                    checked={loc.monitorEnabled}
                    onChange={(e) =>
                      update(index, {
                        monitorEnabled: e.target.checked,
                        alertsEnabled: e.target.checked && loc.alertsEnabled,
                      })
                    }
                  />
                  监控运行状态
                </label>
                <label>
                  <input
                    type="checkbox"
                    checked={loc.alertsEnabled}
                    disabled={!loc.monitorEnabled}
                    onChange={(e) => update(index, { alertsEnabled: e.target.checked })}
                  />
                  异常告警
                </label>
              </div>
            </div>
            <div className="monitor-remove">
              <DeleteIconButton
                label={'移除部署位置 ' + (index + 1)}
                onClick={() => {
                  setPickers(pickers.filter((_, i) => i !== index));
                  onChange(locations.filter((_, i) => i !== index));
                }}
              />
            </div>
          </div>
        );
      })}
      <div className="workbench-actions">
        <button
          type="button"
          className="button secondary small add-action"
          disabled={locations.length >= 100}
          onClick={() => {
            setPickers([...pickers, { key: nextKey.current++, open: false }]);
            onChange([
              ...locations,
              {
                serverId: '',
                type: 'DOCKER',
                selector: initialSelector(projectService ? 'RUNTIME_NAME' : 'CONTAINER_NAME'),
                logsEnabled: withLogs,
                monitorEnabled: true,
                alertsEnabled: false,
              },
            ]);
          }}
        >
          <Plus size={15} />
          添加部署位置
        </button>
        {showCreateActions && (
          <ResourceCreateLink
            adminOnly
            href="#/servers?new=server"
            onReturn={() => refreshResourceLists('/servers')}
          >
            接入服务器
          </ResourceCreateLink>
        )}
      </div>
    </fieldset>
  );
}
