import { useState } from 'react';
import { formatTime, message, post, useResource } from '../../api';
import { ErrorBanner, Modal } from '../../components';

type Meta = {
  id: string;
  serverName: string;
  startedAt: number;
  finishedAt: number | null;
  status: string;
};
type Process = {
  pid: number;
  startTicks: number;
  name: string;
  runtime: string | null;
  value: number;
};
type Data = {
  intervalMs: number;
  cpu: Process[];
  rss: Process[];
  ports: { protocol: string; address: string; port: number; owner: Process | null }[];
  docker: { id: string; name: string; spec: string; address: string | null; port: number | null }[];
  notes: string[];
};
const status: Record<string, string> = {
  SUCCESS: '完成',
  PARTIAL: '部分完成',
  RUNNING: '采集中',
  FAILED: '采集失败',
  INTERRUPTED: '采集中断',
};
const notes: Record<string, string> = {
  PROCESS_LIMIT: '达到进程扫描上限',
  PROCESS_PARTIAL: '部分进程统计不可读',
  PORT_LIMIT: '达到套接字扫描上限',
  PORT_PARTIAL: '部分网络协议表不可读',
  OWNER_LIMIT: '达到进程描述符扫描上限',
  OWNER_PARTIAL: '部分端口归属不可读',
  DOCKER_LIMIT: 'Docker 端口清单已截断',
  DOCKER_PARTIAL: 'Docker 不可用或清单读取不完整',
};
function runtimeLink(host: string, id: string) {
  return (
    '#/service-management?' +
    new URLSearchParams({
      serverId: host,
      instanceId: id,
      type: id.endsWith('.service') ? 'SYSTEMD' : 'DOCKER',
    })
  );
}
function Sample({ data, host }: { data: Data; host: string }) {
  return (
    <>
      <p>
        CPU 按单核 100% 计，多线程可超过 100%。两次采样间隔 {data.intervalMs} ms；内存按 RSS
        字节排序。每项列出前 20 个可读进程。
      </p>
      {!!data.notes.length && (
        <p className="field-note">{data.notes.map((n) => notes[n]).join('；')}</p>
      )}
      {(['cpu', 'rss'] as const).map((type) => (
        <details key={type} open>
          <summary>
            {type === 'cpu' ? 'CPU 增量' : '常驻内存 RSS'} · {data[type].length} 个进程
          </summary>
          <div className="table-scroll">
            <table>
              <thead>
                <tr>
                  <th>进程</th>
                  <th>PID / 启动时钟刻度</th>
                  <th>{type === 'cpu' ? 'CPU %' : 'RSS 字节'}</th>
                  <th>容器或单元</th>
                </tr>
              </thead>
              <tbody>
                {data[type].map((p) => (
                  <tr key={p.pid + '/' + p.startTicks}>
                    <td>{p.name}</td>
                    <td>
                      {p.pid} / {p.startTicks}
                    </td>
                    <td>{p.value.toLocaleString()}</td>
                    <td>
                      {p.runtime ? <a href={runtimeLink(host, p.runtime)}>{p.runtime}</a> : '未知'}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        </details>
      ))}
      <details open>
        <summary>本机 TCP 监听与 UDP 绑定 · {data.ports.length}</summary>
        <div className="table-scroll">
          <table>
            <thead>
              <tr>
                <th>协议</th>
                <th>本机地址</th>
                <th>端口</th>
                <th>观测到的进程</th>
              </tr>
            </thead>
            <tbody>
              {data.ports.map((p, i) => (
                <tr key={i}>
                  <td>{p.protocol}</td>
                  <td>{p.address}</td>
                  <td>{p.port}</td>
                  <td>{p.owner ? p.owner.name + ' · PID ' + p.owner.pid : '未知'}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      </details>
      <details>
        <summary>Docker 端口配置 · {data.docker.length}</summary>
        {data.docker.map((d, i) => (
          <p key={i}>
            <a href={runtimeLink(host, d.id)}>{d.name}</a> · {d.spec} ·{' '}
            {d.port === null
              ? '容器声明暴露'
              : '宿主机发布 ' + (d.address ?? '默认地址') + ' / ' + d.port}
          </p>
        ))}
      </details>
    </>
  );
}
export function IncidentButton({ host, canCapture }: { host: string; canCapture: boolean }) {
  const [open, setOpen] = useState(false);
  return (
    <>
      <button type="button" className="button secondary small" onClick={() => setOpen(true)}>
        现场快照
      </button>
      {open && <IncidentHistory host={host} canCapture={canCapture} close={() => setOpen(false)} />}
    </>
  );
}
function IncidentHistory({
  host,
  canCapture,
  close,
}: {
  host: string;
  canCapture: boolean;
  close: () => void;
}) {
  const path = '/monitoring/servers/' + host + '/snapshots';
  const list = useResource<Meta[]>(path);
  const [id, setId] = useState(''),
    [busy, setBusy] = useState(false),
    [error, setError] = useState('');
  const selected = id || list.data?.[0]?.id;
  const detail = useResource<Meta & { data: Data | null }>(selected ? path + '/' + selected : null);
  async function capture() {
    setBusy(true);
    setError('');
    try {
      const r = await post<Meta>(path, {});
      setId(r.id);
      await list.reload();
    } catch (e) {
      setError(message(e));
    } finally {
      setBusy(false);
    }
  }
  const row = detail.data?.id === selected ? detail.data : undefined;
  return (
    <Modal title="CPU、内存与端口现场快照" onClose={close} busy={busy} wide>
      <div className="form-body">
        <div className="row-actions">
          {canCapture && (
            <button
              type="button"
              className="button primary"
              disabled={busy}
              onClick={() => void capture()}
            >
              {busy ? '采集中' : '采集现场'}
            </button>
          )}
          <button
            type="button"
            disabled={busy}
            onClick={() => {
              void list.reload();
              void detail.reload();
            }}
          >
            刷新记录
          </button>
        </div>
        <p className="field-note">
          仅保留本机最近 20 次手动采集。趋势峰值只有在对应时刻采过现场才有进程和端口记录。
        </p>
        <ErrorBanner error={error || list.error || detail.error} />
        {!!list.data?.length && (
          <label>
            历史快照{' '}
            <select value={selected ?? ''} onChange={(e) => setId(e.target.value)}>
              {list.data.map((s) => (
                <option key={s.id} value={s.id}>
                  {formatTime(s.startedAt)} · {status[s.status]}
                </option>
              ))}
            </select>
          </label>
        )}
        {list.data?.length === 0 && <p>尚无现场快照。</p>}
        {row && (
          <>
            <p>
              {row.serverName} · {formatTime(row.startedAt)} 至{' '}
              {row.finishedAt ? formatTime(row.finishedAt) : '未取得结束时间'} ·{' '}
              {status[row.status]}
            </p>
            {row.status === 'FAILED' && (
              <p>请核对 SSH 身份、网络、Linux /proc 和 Python 3 后重新采集。</p>
            )}
            {row.data && <Sample data={row.data} host={host} />}
          </>
        )}
      </div>
    </Modal>
  );
}
