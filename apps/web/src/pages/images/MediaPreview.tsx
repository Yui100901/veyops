import { useState, type FormEvent } from 'react';
import { api, formatTime, message, post } from '../../api';
import { ErrorBanner, Field } from '../../components';
import type { Server } from '../../models';

type Container = {
  name: string;
  image: string;
  volumes: string[];
  binds: string[];
  networks: string[];
  ports: string[] | null;
};
type Report = {
  platform: string;
  containers: Container[];
  signature: string;
  volumePayloads: string[];
};

type TargetName = { kind: 'container' | 'volume'; name: string };
function validTargetName(kind: TargetName['kind'], name: string) {
  return (
    /^[A-Za-z0-9][A-Za-z0-9_.-]+$/.test(name) && name.length <= (kind === 'container' ? 128 : 512)
  );
}

type TargetCheck = {
  engineId: string;
  observedAt: number;
  resources: (TargetName & { present: boolean })[];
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
        {busy ? '正在核对目标名称' : '核对目标容器和卷名称'}
      </button>
      {resources.length > 256 && <p>一次在线核对最多支持 256 个名称。</p>}
      <ErrorBanner error={error} />
      {result && (
        <section aria-label="目标名称核对结果" aria-live="polite">
          <p>
            Engine {result.engineId} · {formatTime(result.observedAt)}
          </p>
          <ul>
            {result.resources.map(({ kind, name, present }) => (
              <li key={kind + '/' + name}>
                {kind === 'container' ? '容器' : '卷'} <code>{name}</code> ·{' '}
                {present
                  ? kind === 'volume'
                    ? '已有同名卷，内容未核验'
                    : '已有同名容器'
                  : '未发现同名资源'}
              </li>
            ))}
          </ul>
        </section>
      )}
    </>
  );
}

export function MediaPreview({ servers }: { servers: Server[] }) {
  const [files, setFiles] = useState<File[]>([]);
  const [password, setPassword] = useState('');
  const [report, setReport] = useState<Report>();
  const [error, setError] = useState('');
  const [busy, setBusy] = useState(false);
  const [targets, setTargets] = useState<Record<string, string>>({});
  const [server, setServer] = useState('');
  async function inspect(e: FormEvent) {
    e.preventDefault();
    setBusy(true);
    setError('');
    setReport(undefined);
    setTargets({});
    try {
      const form = new FormData();
      for (const file of files) form.append('media', file);
      form.append('passphrase', password);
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
      ] as const)
    : [];
  const resources: TargetName[] = entries.flatMap<TargetName>(([kind, names]) =>
    kind === '容器' || kind === '卷'
      ? names.map((name) => ({
          kind: kind === '容器' ? 'container' : 'volume',
          name: targets[kind + '/' + name] ?? name,
        }))
      : [],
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
                  const invalid =
                    kind === '挂载目录'
                      ? !destination.startsWith('/') ||
                        destination.split('/').some((part) => part === '.' || part === '..')
                      : kind === '容器' || kind === '卷'
                        ? !validTargetName(kind === '容器' ? 'container' : 'volume', destination)
                        : !/^[A-Za-z0-9][A-Za-z0-9_.-]*$/.test(destination);
                  const duplicate =
                    (kind === '容器' || kind === '卷') &&
                    names.some(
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
                            {kind === '挂载目录' ? '请输入规范的绝对目录' : '请输入有效资源名称'}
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
