import { useState } from 'react';
import { message, useResource } from '../../api';
import { ErrorBanner, Field, Loading, Modal } from '../../components';
import type { Server } from '../../models';

type Instance = { id: string; name: string };
type Report = {
  configs: { id: string; config: Record<string, unknown> }[];
  errors: { id: string; message: string }[];
  run: string;
  compose: string;
  notes: string[];
};
const fieldNames: Record<string, string> = {
  name: '名称',
  image: '镜像引用',
  imageId: '镜像 ID',
  project: 'Compose 项目',
  workingDirectory: '工作目录',
  entrypoint: '入口',
  command: '启动参数',
  environment: '环境变量',
  user: '用户',
  labels: '标签',
  ports: '端口',
  mounts: '挂载',
  networks: '网络',
  networkMode: '网络模式',
  restart: '重启策略',
  memory: '内存上限',
  cpus: 'CPU 上限',
  health: '健康检查',
  tty: 'TTY',
  stdin: '标准输入',
  readOnly: '只读根文件系统',
};
function path(host: string, ids: string[], binding?: string) {
  return (
    '/servers/' +
    encodeURIComponent(host) +
    '/runtime-services/container-config?ids=' +
    ids.join(',') +
    (binding ? '&' + new URLSearchParams({ binding }) : '')
  );
}
function Comparison({ serverId, left }: { serverId: string; left: Record<string, unknown> }) {
  const hosts = useResource<Server[]>('/servers');
  const [host, setHost] = useState(serverId),
    [id, setId] = useState('');
  const inventory = useResource<{ items: Instance[]; errors: { message: string }[] }>(
    '/servers/' + host + '/runtime-services?type=DOCKER',
  );
  const other = useResource<Report>(id ? path(host, [id]) : null);
  const right = other.data?.configs.find((c) => c.id === id)?.config;
  const changed = right
    ? [...new Set([...Object.keys(left), ...Object.keys(right)])]
        .sort()
        .filter((k) => JSON.stringify(left[k]) !== JSON.stringify(right[k]))
    : [];
  return (
    <div className="form-body">
      <Field label="对比服务器">
        <select
          value={host}
          onChange={(e) => {
            setHost(e.target.value);
            setId('');
          }}
        >
          {hosts.data?.map((s) => (
            <option key={s.id} value={s.id}>
              {s.name}
            </option>
          ))}
        </select>
      </Field>
      <Field label="对比容器">
        <select value={id} onChange={(e) => setId(e.target.value)}>
          <option value="">选择容器</option>
          {inventory.data?.items.map((i) => (
            <option key={i.id} value={i.id}>
              {i.name} · {i.id.slice(0, 12)}
            </option>
          ))}
        </select>
      </Field>
      <ErrorBanner
        error={
          hosts.error ||
          inventory.error ||
          inventory.data?.errors[0]?.message ||
          other.error ||
          other.data?.errors.find((e) => e.id === id)?.message
        }
      />
      {right &&
        (changed.length ? (
          <div className="table-scroll">
            <table>
              <thead>
                <tr>
                  <th>配置项</th>
                  <th>当前容器</th>
                  <th>对比容器</th>
                </tr>
              </thead>
              <tbody>
                {changed.map((k) => (
                  <tr key={k}>
                    <th>{fieldNames[k] ?? k}</th>
                    <td>
                      <code>{JSON.stringify(left[k]) ?? '未设置'}</code>
                    </td>
                    <td>
                      <code>{JSON.stringify(right[k]) ?? '未设置'}</code>
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        ) : (
          <p>可见配置相同。脱敏值需另行核对。</p>
        ))}
    </div>
  );
}
type SelectedContainer = Instance & { binding: string; image: string | null; serverName: string };
function ConfigOutput({
  serverId,
  ids,
  source,
}: {
  serverId: string;
  ids: string[];
  source?: SelectedContainer;
}) {
  const report = useResource<Report>(path(serverId, ids, source?.binding));
  const [tab, setTab] = useState(source ? 'run' : 'compose'),
    [notice, setNotice] = useState('');
  if (report.error) return <ErrorBanner error={report.error} retry={report.reload} />;
  if (!report.data) return <Loading />;
  const { configs, errors, notes, run, compose } = report.data;
  if (source && (configs.length !== 1 || configs[0].id !== source.id || errors.length)) {
    return (
      <ErrorBanner
        error={errors[0]?.message || '容器身份已变更，请刷新清单。'}
        retry={report.reload}
      />
    );
  }
  const value = tab === 'compose' ? compose : run;
  function download() {
    const u = URL.createObjectURL(
      new Blob([value], {
        type: tab === 'compose' ? 'application/yaml;charset=utf-8' : 'text/plain;charset=utf-8',
      }),
    );
    const a = document.createElement('a');
    a.href = u;
    a.download = tab === 'compose' ? 'compose.yaml' : 'docker-run.txt';
    a.click();
    setTimeout(() => URL.revokeObjectURL(u), 1000);
  }
  return (
    <>
      <div>
        {errors.map((e) => (
          <p key={e.id} role="alert">
            {e.id.slice(0, 12)} · {e.message}
          </p>
        ))}
      </div>
      {!!configs.length && (
        <>
          {source && (
            <div className="runtime-identity">
              <strong>
                {source.serverName} · {source.name}
              </strong>
              <code>容器 ID · {source.id}</code>
              <span>镜像 · {source.image || '未命名'}</span>
              <code>镜像 ID · {String(configs[0].config.imageId ?? '不可用')}</code>
              <p className="field-note">
                只读取当前容器。单个容器的配置不能代表整个 Compose
                项目，依赖服务、健康检查和其他网络连接需单独核对。
              </p>
            </div>
          )}
          <Field label="查看方式">
            <select
              value={tab}
              onChange={(e) => {
                setTab(e.target.value);
                setNotice('');
              }}
            >
              <option value="compose">Compose 草稿</option>
              <option value="run">docker run 文本</option>
              {!source && configs.length === 1 && <option value="diff">对比另一容器</option>}
            </select>
          </Field>
          {tab === 'diff' ? (
            <Comparison serverId={serverId} left={configs[0]!.config} />
          ) : (
            <>
              <p className="field-note">
                草稿使用本机镜像 ID。复用前请核对命令、挂载、权限与网络，并补填脱敏值。
              </p>
              <textarea aria-label="配置文本" value={value} readOnly rows={13} spellCheck={false} />
              <div className="workbench-actions">
                <button
                  type="button"
                  className="button secondary small"
                  onClick={async () => {
                    try {
                      await navigator.clipboard.writeText(value);
                      setNotice('已复制');
                    } catch (err) {
                      setNotice(message(err));
                    }
                  }}
                >
                  复制
                </button>
                <button type="button" className="button secondary small" onClick={download}>
                  下载
                </button>
                {notice && <span role="status">{notice}</span>}
              </div>
            </>
          )}
          {!!notes.length && (
            <ul>
              {notes.map((n) => (
                <li key={n}>{n}</li>
              ))}
            </ul>
          )}
        </>
      )}
    </>
  );
}
export function ContainerConfigDialog({
  serverId,
  instances,
  source,
  close,
}: {
  serverId: string;
  instances: Instance[];
  source?: SelectedContainer;
  close: () => void;
}) {
  const [ids, setIds] = useState<string[]>(instances.length === 1 ? [instances[0]!.id] : []);
  const [submitted, setSubmitted] = useState(ids);
  if (source)
    return (
      <Modal wide title="还原运行命令" onClose={close}>
        <div className="form-body">
          <ConfigOutput
            key={serverId + source.id + source.binding}
            serverId={serverId}
            ids={[source.id]}
            source={source}
          />
        </div>
      </Modal>
    );
  return (
    <Modal wide title="导出与对比容器配置" onClose={close}>
      <div className="form-body">
        <Field label="容器实例（最多 16 个）">
          <select
            multiple
            value={ids}
            onChange={(e) => {
              setIds(Array.from(e.target.selectedOptions, (o) => o.value));
              setSubmitted([]);
            }}
          >
            {instances.map((i) => (
              <option key={i.id} value={i.id}>
                {i.name} · {i.id.slice(0, 12)}
              </option>
            ))}
          </select>
        </Field>
        <button
          type="button"
          className="button secondary"
          disabled={!ids.length || ids.length > 16}
          onClick={() => setSubmitted([...ids])}
        >
          读取配置
        </button>
        {!!submitted.length && (
          <ConfigOutput key={serverId + submitted.join()} serverId={serverId} ids={submitted} />
        )}
      </div>
    </Modal>
  );
}
