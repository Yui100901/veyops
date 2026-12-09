import { useState } from 'react';
import type { Server, ServerGroup } from '../../models';
import { post, message, formatTime } from '../../api';
import { Modal, ErrorBanner } from '../../components';
import { GroupedTargetPicker } from '../operations/CompactTargetPicker';
import type { TargetSelection } from '../operations/BatchTargets';
type Resource = {
  name: string;
  driver: string;
  containers: string[];
  bytes?: number | null;
  subnets?: { subnet?: string; gateway?: string }[];
};
type Report = {
  servers: {
    serverId: string;
    name?: string;
    error?: string;
    report?: {
      version: string;
      observedAt: number;
      errors: string[];
      completeContainerList: boolean;
      containers: {
        id: string;
        name: string;
        state: string;
        health: string | null;
        ports: { ip?: string; host?: number; container: number; protocol: string }[];
        networks: { name: string; ipv4?: string; ipv6?: string }[];
        mounts: { name?: string; type: string; target: string; writable: boolean }[];
      }[];
      networks: Resource[];
      volumes: Resource[];
    };
  }[];
};
export function DockerResourceReport({
  servers,
  groups,
  host,
  close,
}: {
  servers: Server[];
  groups: ServerGroup[];
  host: string;
  close: () => void;
}) {
  const [selected, setSelected] = useState<TargetSelection>({ serverIds: [host] }),
    [data, setData] = useState<Report>(),
    [error, setError] = useState(''),
    [busy, setBusy] = useState(false);
  async function collect() {
    setBusy(true);
    setError('');
    setData(undefined);
    try {
      setData(await post<Report>('/images/diagnostics', { serverIds: selected.serverIds }));
    } catch (e) {
      setError(message(e));
    } finally {
      setBusy(false);
    }
  }
  function download() {
    const url = URL.createObjectURL(
      new Blob([JSON.stringify(data, null, 2)], { type: 'application/json' }),
    );
    const a = document.createElement('a');
    a.href = url;
    a.download = 'docker-resource-report.json';
    a.click();
    setTimeout(() => URL.revokeObjectURL(url), 1000);
  }
  return (
    <Modal wide title="Docker 资源诊断" onClose={close}>
      <div className="form-body">
        <GroupedTargetPicker
          label="报告服务器"
          servers={servers}
          groups={groups}
          selection={selected}
          onChange={(s) => {
            setSelected(s);
            setData(undefined);
          }}
          maxServers={20}
          fixedServers
          disabled={busy}
        />
        <div className="workbench-actions">
          <button
            type="button"
            disabled={busy || !selected.serverIds?.length}
            className="button primary"
            onClick={collect}
          >
            {busy ? '采集中…' : '生成报告'}
          </button>
          {data && (
            <button type="button" className="button secondary" onClick={download}>
              下载 JSON
            </button>
          )}
        </div>
        <ErrorBanner error={error} />
        {data?.servers.map((r) => (
          <section key={r.serverId}>
            <h3>{r.name ?? servers.find((s) => s.id === r.serverId)?.name ?? r.serverId}</h3>
            <ErrorBanner error={r.error || r.report?.errors.join('；')} />
            {r.report && (
              <>
                <p>
                  Engine {r.report.version} · {formatTime(r.report.observedAt)}
                </p>
                <details>
                  <summary>容器（{r.report.containers.length}）</summary>
                  <ul>
                    {r.report.containers.map((c) => (
                      <li key={c.id}>
                        <details>
                          <summary>
                            {c.name} · {c.state}
                            {c.health ? ' · ' + c.health : ''}
                          </summary>
                          <dl>
                            <dt>端口</dt>
                            <dd>
                              {c.ports
                                .map((p) =>
                                  [
                                    p.host ? (p.ip || '*') + ':' + p.host + ' → ' : '',
                                    p.container,
                                    '/',
                                    p.protocol,
                                  ].join(''),
                                )
                                .join('、') || '无'}
                            </dd>
                            <dt>网络</dt>
                            <dd>
                              {c.networks
                                .map((n) => [n.name, n.ipv4, n.ipv6].filter(Boolean).join(' '))
                                .join('、') || '无'}
                            </dd>
                            <dt>挂载</dt>
                            <dd>
                              {c.mounts
                                .map(
                                  (m) =>
                                    (m.name || m.type) +
                                    ' → ' +
                                    m.target +
                                    ' (' +
                                    (m.writable ? '读写' : '只读') +
                                    ')',
                                )
                                .join('、') || '无'}
                            </dd>
                          </dl>
                        </details>
                      </li>
                    ))}
                  </ul>
                </details>
                {(['networks', 'volumes'] as const).map((key) => (
                  <details key={key}>
                    <summary>
                      {key === 'volumes' ? '卷' : '网络'}（{r.report![key].length}）
                    </summary>
                    <ul>
                      {r.report![key].map((resource) => (
                        <li key={resource.name}>
                          {resource.name} · {resource.driver} ·{' '}
                          {resource.containers.join('、') ||
                            (r.report!.completeContainerList ? '未观察到引用' : '引用未知')}
                          {resource.subnets
                            ?.map((s) => [s.subnet, s.gateway].filter(Boolean).join(' / '))
                            .filter(Boolean)
                            .map((s, i) => (
                              <small key={i}> · {s}</small>
                            ))}
                          {key === 'volumes' &&
                            ' · ' + (resource.bytes == null ? '用量未知' : resource.bytes + ' B')}
                        </li>
                      ))}
                    </ul>
                  </details>
                ))}
              </>
            )}
          </section>
        ))}
      </div>
    </Modal>
  );
}
