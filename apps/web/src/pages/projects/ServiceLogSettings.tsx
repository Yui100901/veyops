import { Field } from '../../components';
import type { ServiceLogCollection } from '../../models';
import { BatchTargetPicker } from '../operations/CompactTargetPicker';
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
      <summary>部署命令示例</summary>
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
  onChange,
  runtimeName,
  disabled,
  showCreateActions,
}: {
  value: ServiceLogCollection;
  onChange: (value: ServiceLogCollection) => void;
  runtimeName?: string;
  disabled?: boolean;
  showCreateActions?: boolean;
}) {
  return (
    <fieldset className="service-log-settings" disabled={disabled}>
      <legend>运行日志</legend>
      <label className="checkbox-line">
        <input
          type="checkbox"
          checked={value.enabled}
          onChange={(e) => onChange({ ...value, enabled: e.target.checked })}
        />{' '}
        启用服务日志采集
      </label>
      {runtimeName && (
        <div>
          固定运行名 <code>{runtimeName}</code>
        </div>
      )}
      {value.enabled && (
        <>
          <div className="service-log-settings-grid">
            <Field label="日志来源">
              <select
                value={value.mode}
                onChange={(e) =>
                  onChange({ ...value, mode: e.target.value === 'SYSTEMD' ? 'SYSTEMD' : 'DOCKER' })
                }
              >
                <option value="DOCKER">Docker 容器</option>
                <option value="SYSTEMD">systemd 单元</option>
              </select>
            </Field>
            <div className="service-log-target">
              <span className="field-label">采集目标</span>
              <BatchTargetPicker
                label="选择采集服务器"
                selection={{ serverIds: value.serverIds }}
                fixedServers
                maxServers={100}
                showCreateActions={showCreateActions}
                disabled={disabled}
                onChange={({ serverIds = [] }) => onChange({ ...value, serverIds })}
              />
            </div>
          </div>
          {!runtimeName && (
            <p className="field-note">
              保存后分配固定运行名。关联此服务的执行流可通过{' '}
              <code>VEYOPS_SERVICE_RUNTIME_NAME</code> 使用该名称。
            </p>
          )}
          <RuntimeNameHelp runtimeName={runtimeName} mode={value.mode} />
        </>
      )}
    </fieldset>
  );
}
