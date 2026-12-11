import { useState, type FormEvent } from 'react';
import { api, formatTime, message, post } from '../../api';
import { ErrorBanner, Field } from '../../components';
import type { Server } from '../../models';

type Container = {
  name: string;
  image: string;
  embeddedImage: boolean;
  volumes: string[];
  binds: string[];
  networks: string[];
  ports: string[] | null;
  publishedPorts: string[];
};
type Report = {
  platform: string;
  containers: Container[];
  signature: string;
  volumePayloads: string[];
};

const resourceKinds = {
  容器: 'container',
  卷: 'volume',
  网络: 'network',
  发布端口: 'port',
  挂载目录: 'bind',
} as const;
type TargetName = { kind: (typeof resourceKinds)[keyof typeof resourceKinds]; name: string };
function validTargetName(kind: TargetName['kind'], name: string) {
  if (kind === 'bind')
    return (
      name.startsWith('/') &&
      name.length <= 4096 &&
      name
        .slice(1)
        .split('/')
        .every((p) => p !== '' && p !== '.' && p !== '..')
    );
  if (kind === 'port')
    return /^(?:\*|[\d.]+|\[[a-fA-F\d:.]+\]):[1-9]\d{0,4}(?:-[1-9]\d{0,4})?\/(?:tcp|udp|sctp)$/.test(
      name,
    );
  if (kind === 'network') return /^[A-Za-z0-9][A-Za-z0-9_.-]{0,511}$/.test(name);
  return (
    /^[A-Za-z0-9][A-Za-z0-9_.-]+$/.test(name) && name.length <= (kind === 'container' ? 128 : 512)
  );
}

const pathStates = {
  EMPTY: '目录为空',
  NONEMPTY: '目录含已有数据',
  FILE: '普通文件',
  MISSING: '路径不存在',
  UNSAFE: '路径含链接或不支持的类型',
  UNKNOWN: '无法核实路径或内容',
} as const;
type TargetCheck = {
  engineId: string;
  observedAt: number;
  resources: (TargetName & { present: boolean; pathState?: keyof typeof pathStates })[];
};

function CheckTargetNames({ serverId, resources }: { serverId: string; resources: TargetName[] }) {
  const [result, setResult] = useState<TargetCheck>();
  const [error, setError] = useState('');
  const [busy, setBusy] = useState(false);
  const valid =
    resources.length > 0 &&
    resources.length <= 256 &&
    resources.every((r) => validTargetName(r.kind, r.name)) &&
    new Set(resources.map((r) => r.kind + '/' + r.name)).size === resources.length;
  async function check() {
    setBusy(true);
    setError('');
    setResult(undefined);
    try {
      setResult(
        await post<TargetCheck>(`/app-transfers/servers/${serverId}/media-target-check`, {
          resources,
        }),
      );
    } catch (e) {
      setError(message(e));
    } finally {
      setBusy(false);
    }
  }
  return (
    <>
      <button type="button" className="button secondary" onClick={check} disabled={busy || !valid}>
        {busy ? '正在核对目标资源' : '核对目标资源'}
      </button>
      {resources.length > 256 && <p>一次在线核对最多支持 256 项资源。</p>}
      <ErrorBanner error={error} />
      {result && (
        <section aria-label="目标资源核对结果" aria-live="polite">
          <p>目录状态来自目标 SSH 账户。已有卷需要保留，恢复前须重新核验。</p>
          <p>
            Engine {result.engineId} · {formatTime(result.observedAt)}
          </p>
          <ul>
            {result.resources.map(({ kind, name, present, pathState }) => (
              <li key={kind + '/' + name}>
                {
                  {
                    container: '容器',
                    volume: '卷',
                    network: '网络',
                    port: '发布端口',
                    bind: '挂载目录',
                  }[kind]
                }{' '}
                <code>{name}</code> ·{' '}
                {kind === 'bind'
                  ? pathStates[pathState ?? 'UNKNOWN']
                  : present
                    ? {
                        container: '已有同名容器',
                        volume: '已有同名卷 · ' + pathStates[pathState ?? 'UNKNOWN'],
                        network: '已有同名网络，配置未核验',
                        port: '与 Engine 已发布端口重叠',
                      }[kind]
                    : kind === 'port'
                      ? 'Engine 未报告重叠的发布端口'
                      : '未发现同名资源'}
              </li>
            ))}
          </ul>
        </section>
      )}
    </>
  );
}

export function MediaPreview({ servers, updated }: { servers: Server[]; updated: () => void }) {
  const [registered, setRegistered] = useState('');
  const [files, setFiles] = useState<File[]>([]);
  const [password, setPassword] = useState('');
  const [report, setReport] = useState<Report>();
  const [error, setError] = useState('');
  const [busy, setBusy] = useState(false);
  const [targets, setTargets] = useState<Record<string, string>>({});
  const [server, setServer] = useState('');
  function uploadBody() {
    const form = new FormData();
    for (const file of files) form.append('media', file);
    form.append('passphrase', password);
    return form;
  }
  async function register() {
    setBusy(true);
    setError('');
    try {
      const result = await api<{ name: string }>('/app-transfers/packages/media-import', {
        method: 'POST',
        body: uploadBody(),
      });
      setRegistered(result.name);
      updated();
    } catch (e) {
      setError(message(e));
    } finally {
      setBusy(false);
    }
  }
  async function inspect(e: FormEvent) {
    e.preventDefault();
    setBusy(true);
    setError('');
    setReport(undefined);
    setTargets({});
    try {
      setRegistered('');
      const form = uploadBody();
      setReport(
        await api<Report>('/app-transfers/packages/media-preview', { method: 'POST', body: form }),
      );
    } catch (e) {
      setError(message(e));
    } finally {
      setBusy(false);
    }
  }
  const entries = report
    ? ([
        ['容器', report.containers.map((c) => c.name)],
        ['卷', [...new Set(report.containers.flatMap((c) => c.volumes))]],
        ['挂载目录', [...new Set(report.containers.flatMap((c) => c.binds))]],
        ['网络', [...new Set(report.containers.flatMap((c) => c.networks))]],
        ['发布端口', [...new Set(report.containers.flatMap((c) => c.publishedPorts))]],
      ] as const)
    : [];
  const resources: TargetName[] = entries.flatMap(([kind, names]) =>
    names.map((name) => ({ kind: resourceKinds[kind], name: targets[kind + '/' + name] ?? name })),
  );
  return (
    <form onSubmit={inspect}>
      <Field label="预检 docker-manager 离线包">
        <input
          type="file"
          multiple
          required
          disabled={busy}
          onChange={(e) => {
            setFiles(Array.from(e.target.files ?? []));
            setReport(undefined);
            setError('');
          }}
        />
        <small>分卷包请同时选择全部分卷和 .parts.json。</small>
      </Field>
      <Field label="归档解密口令（选填）">
        <input
          type="password"
          autoComplete="off"
          disabled={busy}
          value={password}
          onChange={(e) => {
            setPassword(e.target.value);
            setReport(undefined);
          }}
        />
      </Field>
      <button className="button secondary" disabled={busy || !files.length}>
        {busy ? '正在校验' : '校验并预览映射'}
      </button>
      <ErrorBanner error={error} />
      {report && (
        <section aria-label="离线包预检结果">
          <p>
            校验和已验证 · {report.signature}
            {report.platform && ' · ' + report.platform}
          </p>
          {report.containers.some((c) => !c.embeddedImage) ? (
            <p>此包引用了外部镜像。平台登记需要每个容器带有内嵌镜像；也可使用 dm restore 并在目标准备相应镜像。</p>
          ) : registered ? (
            <p role="status">已登记 {registered}，可在跨机恢复中选择该包。</p>
          ) : (
            <button type="button" className="button secondary" disabled={busy} onClick={register}>
              登记带内嵌镜像的包用于恢复
            </button>
          )}
          {report.containers.map((c) => (
            <p key={c.name}>
              <strong>{c.name}</strong> · {c.image}
              {c.ports?.length ? ' · ' + c.ports.join('、') : ''}
            </p>
          ))}
          <p>
            可恢复的卷数据：
            {report.volumePayloads.length
              ? report.volumePayloads.join('、')
              : '无。此格式仅记录卷元数据。'}
          </p>
          <table>
            <thead>
              <tr>
                <th>资源</th>
                <th>来源</th>
                <th>目标映射预览</th>
              </tr>
            </thead>
            <tbody>
              {entries.flatMap(([kind, names]) =>
                names.map((name) => {
                  const key = kind + '/' + name;
                  const destination = targets[key] ?? name;
                  const invalid = !validTargetName(resourceKinds[kind], destination);
                  const duplicate = names.some(
                    (other) =>
                      other !== name && (targets[kind + '/' + other] ?? other) === destination,
                  );
                  return (
                    <tr key={key}>
                      <td>{kind}</td>
                      <td>{name}</td>
                      <td>
                        <input
                          aria-label={key + ' 的目标名称'}
                          value={destination}
                          aria-invalid={invalid || duplicate}
                          onChange={(e) => setTargets({ ...targets, [key]: e.target.value })}
                        />
                        {invalid && (
                          <small role="alert">
                            {kind === '挂载目录'
                              ? '请输入规范的绝对目录'
                              : kind === '发布端口'
                                ? '示例：*:8080/tcp 或 [::1]:8000-8010/udp'
                                : '请输入有效资源名称'}
                          </small>
                        )}
                        {duplicate && <small role="alert">目标{kind}名称重复</small>}
                      </td>
                    </tr>
                  );
                }),
              )}
            </tbody>
          </table>
          <p>
            端口核对覆盖目标 Engine
            报告的固定发布端口。动态端口在创建时分配，主机其他进程的监听情况需单独确认。
          </p>
          <Field label="在线核对目标服务器">
            <select value={server} onChange={(e) => setServer(e.target.value)}>
              <option value="">选择服务器</option>
              {servers.map((s) => (
                <option key={s.id} value={s.id}>
                  {s.name} · {s.host}
                </option>
              ))}
            </select>
          </Field>
          {server && (
            <CheckTargetNames
              key={JSON.stringify([server, resources])}
              serverId={server}
              resources={resources}
            />
          )}
        </section>
      )}
    </form>
  );
}
