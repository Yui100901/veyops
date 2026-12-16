import type { ServiceLogCollection } from '../../models';
import { LocationFields } from '../service-monitor/LocationFields';
import {
  collectionLocations,
  locationInput,
  type ServiceNameDraft,
} from '../service-monitor/monitor-types';
import './service-logs.css';

export const defaultLogCollection: ServiceLogCollection = {
  enabled: false,
  mode: 'DOCKER',
  serverIds: [],
};

export function RuntimeNameHelp({
  runtimeName,
  mode,
}: {
  runtimeName?: string;
  mode: ServiceLogCollection['mode'];
}) {
  return (
    <details className="service-log-examples">
      <summary>{mode === 'DOCKER' ? 'Docker' : 'systemd'} 部署命令示例</summary>
      {mode === 'DOCKER' ? (
        <>
          <p>用容器名匹配单个实例，或给多个实例加上同一服务标签。将示例中的镜像换成实际镜像。</p>
          <pre>
            {
              'docker run -d --name "$VEYOPS_SERVICE_RUNTIME_NAME" \\\n  --label "io.veyops.service=$VEYOPS_SERVICE_RUNTIME_NAME" \\\n  nginx:alpine'
            }
          </pre>
          <p>
            Compose 可用标签关联副本。执行 <code>docker compose up -d</code> 时由 Compose 展开变量。
          </p>
          <pre>
            {
              'services:\n  web:\n    image: nginx:alpine\n    labels:\n      io.veyops.service: "${VEYOPS_SERVICE_RUNTIME_NAME:?请从已关联服务的执行流部署}"'
            }
          </pre>
        </>
      ) : (
        <>
          <p>把项目中的 unit 文件安装为此服务对应的单元，再启动服务。</p>
          <pre>
            {
              'sudo install -m 0644 ./app.service "/etc/systemd/system/${VEYOPS_SERVICE_RUNTIME_NAME}.service"\nsudo systemctl daemon-reload\nsudo systemctl enable --now "${VEYOPS_SERVICE_RUNTIME_NAME}.service"'
            }
          </pre>
          {runtimeName && (
            <p>
              采集单元 <code>{runtimeName}.service</code>
            </p>
          )}
        </>
      )}
    </details>
  );
}

export function ServiceLogSettings({
  value,
  serviceName,
  onChange,
  runtimeName,
  disabled,
  showCreateActions,
}: {
  value: ServiceLogCollection;
  serviceName?: ServiceNameDraft;
  onChange: (value: ServiceLogCollection, suggestion?: ServiceNameDraft) => void;
  runtimeName?: string;
  disabled?: boolean;
  showCreateActions?: boolean;
}) {
  const locations = collectionLocations(value);
  const modes = new Set(
    locations.filter((loc) => loc.selector.kind === 'RUNTIME_NAME').map((loc) => loc.type),
  );
  return (
    <div className="service-log-settings-block">
      <LocationFields
        locations={locations}
        projectService
        runtimeName={runtimeName}
        disabled={disabled}
        showCreateActions={showCreateActions}
        serviceName={serviceName}
        onChange={(items, suggestion) => {
          const enabled = items.filter((loc) => loc.logsEnabled);
          onChange(
            {
              locations: items.map(locationInput),
              enabled: enabled.length > 0,
              mode: enabled[0]?.type ?? 'DOCKER',
              serverIds: [...new Set(enabled.map((loc) => loc.serverId).filter(Boolean))],
            },
            suggestion,
          );
        }}
      />
      {[...modes].map((mode) => (
        <RuntimeNameHelp key={mode} mode={mode} runtimeName={runtimeName} />
      ))}
    </div>
  );
}
