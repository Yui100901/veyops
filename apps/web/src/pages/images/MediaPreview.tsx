import { useState, type FormEvent } from 'react';
import { api, message } from '../../api';
import { ErrorBanner, Field } from '../../components';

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

export function MediaPreview() {
  const [files, setFiles] = useState<File[]>([]);
  const [password, setPassword] = useState('');
  const [report, setReport] = useState<Report>();
  const [error, setError] = useState('');
  const [busy, setBusy] = useState(false);
  const [targets, setTargets] = useState<Record<string, string>>({});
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
                  return (
                    <tr key={key}>
                      <td>{kind}</td>
                      <td>{name}</td>
                      <td>
                        <input
                          aria-label={key + ' 的目标名称'}
                          value={targets[key] ?? name}
                          onChange={(e) => setTargets({ ...targets, [key]: e.target.value })}
                        />
                      </td>
                    </tr>
                  );
                }),
              )}
            </tbody>
          </table>
        </section>
      )}
    </form>
  );
}
