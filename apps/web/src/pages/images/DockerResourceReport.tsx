import { useState } from 'react';
import type { Server, ServerGroup } from '../../models';
import { post, message, formatTime, useResource } from '../../api';
import { Modal, ErrorBanner } from '../../components';
import { GroupedTargetPicker } from '../operations/CompactTargetPicker';
import type { TargetSelection } from '../operations/BatchTargets';
type Resource = {
  name: string;
  driver: string;
  containers: string[];
  bytes?: number | null;
  consumers?: { name: string; writable: boolean }[];
  subnets?: { subnet?: string; gateway?: string }[];
};
type Report = {
  budget: string;
  registry?: { source: string; at: number; message: string };

  servers: {
    serverId: string;
    name?: string;
    error?: string;
    doctor?: {
      observedAt: number;
      error?: string;
      report?: {
        status: string;
        checks: { kind: string; failure?: string; resource_id?: string }[];
        evaluation: {
          findings?: { message: string; level: string }[];
          thresholds?: { metric: string; actual: number; maximum: number }[];
        };
      };
    };
    hostObservation?: { source: string; at: number | null; status: string };
    layer?: {
      complete: boolean;
      observedAt: number;
      images: {
        id: string;
        tags: string[];
        bytes: number | null;
        sharedBytes: number | null;
        layers: string[] | null;
      }[];
      sharedLayers: { layer: string; images: string[] }[];
      restarts: Record<string, number | null>;
    };
    logs?: {
      containerId: string;
      at: number;
      error?: string;
      matches?: { line: number; text: string }[];
    }[];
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
  imageId,
  containerId,
}: {
  servers: Server[];
  groups: ServerGroup[];
  host: string;
  close: () => void;
  imageId?: string;
  containerId?: string;
}) {
  const [selected, setSelected] = useState<TargetSelection>({ serverIds: [host] }),
    [data, setData] = useState<Report>(),
    [error, setError] = useState(''),
    [busy, setBusy] = useState(false);
  const [registry, setRegistry] = useState(''),
    [logs, setLogs] = useState(false);
  const registries = useResource<{ id: string; name: string }[]>('/registries');
  async function collect() {
    setBusy(true);
    setError('');
    setData(undefined);
    try {
      setData(
        await post<Report>('/docker-evidence', {
          serverIds: selected.serverIds,
          logs,
          ...(registry && { registryId: registry }),
          ...(imageId && { imageId }),
          ...(containerId && { containerId }),
        }),
      );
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
        <label>
          Registry 观测{' '}
          <select
            disabled={busy}
            value={registry}
            onChange={(e) => {
              setRegistry(e.target.value);
              setData(undefined);
            }}
          >
            <option value="">跳过</option>
            {registries.data?.map((r) => (
              <option key={r.id} value={r.id}>
                {r.name}
              </option>
            ))}
          </select>
        </label>
        <label>
          <input
            type="checkbox"
            disabled={busy}
            checked={logs}
            onChange={(e) => {
              setLogs(e.target.checked);
              setData(undefined);
            }}
          />
          包含脱敏异常日志上下文
        </label>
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
        {data?.budget && <p>{data.budget}</p>}
        {data?.registry && (
          <p>
            {data.registry.source} · {formatTime(data.registry.at)} · {data.registry.message}
          </p>
        )}
        {data?.servers.map((r) => (
          <section key={r.serverId}>
            <h3>{r.name ?? servers.find((s) => s.id === r.serverId)?.name ?? r.serverId}</h3>
            <ErrorBanner error={r.error || r.report?.errors.join('；')} />
            {r.doctor && (
              <details>
                <summary>Engine 诊断 · {r.doctor.report?.status ?? '不可核验'}</summary>
                <p>{formatTime(r.doctor.observedAt)}</p>
                <ErrorBanner error={r.doctor.error} />
                {r.doctor.report?.evaluation.thresholds?.map((t) => (
                  <p key={t.metric}>
                    {t.metric} · {t.actual} / {t.maximum}
                  </p>
                ))}
                {r.doctor.report?.evaluation.findings?.map((f, i) => (
                  <p key={i}>
                    {f.level} · {f.message}
                  </p>
                ))}
                {r.doctor.report?.checks
                  .filter((c) => c.failure)
                  .map((c, i) => (
                    <p key={i}>
                      {c.kind} {c.resource_id} · {c.failure}
                    </p>
                  ))}
              </details>
            )}
            {r.hostObservation && (
              <p>
                {r.hostObservation.source} · {r.hostObservation.status} ·{' '}
                {r.hostObservation.at ? formatTime(r.hostObservation.at) : '时间未知'}
              </p>
            )}
            {r.layer ? (
              <details>
                <summary>镜像层与共享关系（{r.layer.images.length}）</summary>
                <p>
                  {r.layer.complete ? '已覆盖当前镜像' : '部分镜像或层不可读'} ·{' '}
                  {formatTime(r.layer.observedAt)}
                </p>
                {r.layer.images.map((i) => (
                  <p key={i.id}>
                    <code>{i.tags.join('、') || i.id}</code> · {i.layers?.length ?? '未知'} 层 ·
                    共享 {i.sharedBytes ?? '未知'} B
                  </p>
                ))}
                {r.layer.sharedLayers.map((l) => (
                  <p key={l.layer}>
                    <code>{l.layer}</code> · {l.images.length} 个镜像引用
                  </p>
                ))}
              </details>
            ) : (
              <p>镜像层证据未知</p>
            )}
            {!!r.logs?.length && (
              <details>
                <summary>脱敏日志命中与上下文</summary>
                {r.logs.map((l) => (
                  <div key={l.containerId}>
                    <code>{l.containerId}</code> · {formatTime(l.at)}
                    <pre>
                      {l.error ??
                        (l.matches?.map((x) => x.line + ' ' + x.text).join('\n') ||
                          '采样窗口内无命中')}
                    </pre>
                  </div>
                ))}
              </details>
            )}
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
                            <dt>重启次数</dt>
                            <dd>{r.layer?.restarts[c.id] ?? '未知'}</dd>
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
                          {(
                            resource.consumers?.map(
                              (c) => c.name + (c.writable ? '（读写）' : '（只读）'),
                            ) ?? resource.containers
                          ).join('、') ||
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
