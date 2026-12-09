import { useState } from 'react';
import { formatTime, message, post, useResource } from '../../api';
import { ErrorBanner, Modal, Loading } from '../../components';
type Mount = {
  type: string | null;
  name: string | null;
  source: string | null;
  target: string | null;
  rw: boolean | null;
};
type Container = {
  id: string;
  name: string;
  state: string | null;
  hints: string | null;
  services: {
    id: string;
    name: string;
    projectId: string;
    projectName: string;
    candidate: boolean;
  }[];
  mounts: Mount[] | null;
};
type Volume = {
  name: string;
  scope: string | null;
  driver: string | null;
  mountpoint: string | null;
};
type Inventory = { engine: string; containers: Container[]; volumes: Volume[]; notes: string[] };
type Header = {
  id: string;
  serverName: string;
  startedAt: number;
  finishedAt: number | null;
  status: string;
};
const status: Record<string, string> = {
  RUNNING: '采集中',
  FAILED: '采集失败',
  PARTIAL: '部分完成',
  SUCCESS: '完成',
  INTERRUPTED: '中断',
};
const notes: Record<string, string> = {
  CONTAINER_LIST: '容器列表未完整读取',
  CONTAINER_LIMIT: '容器数超过 256',
  CONTAINER_INSPECT: '部分容器 inspect 不可用',
  VOLUME_LIST: '卷列表未完整读取',
  VOLUME_LIMIT: '卷数超过 256',
  VOLUME_INSPECT: '部分卷属性不可读',
  MOUNT_LIMIT: '超过 2048 条挂载',
  INSPECT_PARTIAL: '部分元数据不可读',
  OUTPUT_LIMIT: '报告超出大小限制',
};
function mode(m: Mount) {
  return m.rw === null ? '未知' : m.rw ? '可写' : '只读';
}
function Relations({ c }: { c: Container }) {
  return (
    <>
      {c.services.map((s, i) => (
        <a key={i} href={'#/projects/' + s.projectId + '/services?serviceId=' + s.id}>
          {s.projectName} / {s.name}
          {s.candidate ? '（候选）' : ''}{' '}
        </a>
      ))}
    </>
  );
}
function ContainerMounts({ c }: { c: Container }) {
  return (
    <>
      <p>
        {c.name} · {c.state ?? '状态未知'} <Relations c={c} />
      </p>
      {c.mounts === null ? (
        <p>inspect 不可用。列表线索：{c.hints || '未知'}。目标、类型和读写模式未核实。</p>
      ) : c.mounts.length ? (
        <div className="table-scroll">
          <table>
            <thead>
              <tr>
                <th>类型</th>
                <th>卷名 / 来源</th>
                <th>容器内目标</th>
                <th>读写模式</th>
              </tr>
            </thead>
            <tbody>
              {c.mounts.map((m, i) => (
                <tr key={i}>
                  <td>{m.type ?? '未知'}</td>
                  <td>{[m.name, m.source].filter(Boolean).join(' · ') || '未知'}</td>
                  <td>{m.target ?? '未知'}</td>
                  <td>{mode(m)}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      ) : (
        <p>该次 inspect 未返回挂载项。</p>
      )}
    </>
  );
}
function Sources({ report, host }: { report: Inventory; host: string }) {
  const [q, setQuery] = useState('');
  const sources = new Map<
    string,
    { kind: string; source: string; volume?: Volume; refs: { c: Container; m: Mount }[] }
  >();
  for (const v of report.volumes)
    sources.set('volume/' + v.name, { kind: 'volume', source: v.name, volume: v, refs: [] });
  for (const c of report.containers)
    for (const m of c.mounts ?? []) {
      const source = m.type === 'volume' ? m.name : m.type === 'bind' ? m.source : null;
      if (!source) continue;
      const key = m.type + '/' + source;
      const group = sources.get(key) ?? { kind: m.type!, source, refs: [] };
      group.refs.push({ c, m });
      sources.set(key, group);
    }
  const incomplete = report.notes.some(
    (n) => !['VOLUME_LIMIT', 'VOLUME_LIST', 'VOLUME_INSPECT'].includes(n),
  );
  const shown = [...sources.values()]
    .filter((s) => s.source.includes(q))
    .sort((a, b) => a.source.localeCompare(b.source));
  return (
    <>
      <label>
        查卷名或绑定源路径{' '}
        <input type="search" value={q} onChange={(e) => setQuery(e.target.value)} />
      </label>
      <p className="field-note">
        卷按本机引擎和实际卷名归集，bind
        按完整源路径归集。父子路径分别列出，路径别名未经核实。卷大小未知。
      </p>
      {shown.map((s) => (
        <details key={s.kind + '/' + s.source}>
          <summary>
            {s.kind} · {s.source} · 已核实 {new Set(s.refs.map((r) => r.c.id)).size} 个容器
            {incomplete ? '，总数未知' : ''}
          </summary>
          {s.kind === 'volume' && (
            <p>
              驱动 {s.volume?.driver ?? '未知'} · 作用域 {s.volume?.scope ?? '未知'} · 引擎挂载位置{' '}
              {s.volume?.mountpoint ?? '未知'}
            </p>
          )}
          {s.refs.map(({ c, m }, i) => (
            <p key={i}>
              <a
                href={
                  '#/service-management?' +
                  new URLSearchParams({ serverId: host, type: 'DOCKER', instanceId: c.id })
                }
              >
                {c.name}
              </a>{' '}
              · {c.state ?? '状态未知'} · {m.target ?? '目标未知'} · {mode(m)} <Relations c={c} />
            </p>
          ))}
        </details>
      ))}
      {!shown.length && <p>已核实来源中没有匹配项。</p>}
      <details>
        <summary>按容器查看 · {report.containers.length}</summary>
        {report.containers.map((c) => (
          <details key={c.id}>
            <summary>
              {c.name} · {c.state ?? '未知'}
            </summary>
            <ContainerMounts c={c} />
          </details>
        ))}
      </details>
    </>
  );
}
export function MountReportDialog({
  host,
  instance,
  canEdit,
  close,
}: {
  host: string;
  instance?: string;
  canEdit: boolean;
  close: () => void;
}) {
  const base = '/servers/' + host + '/docker-mount-reports';
  const list = useResource<Header[]>(base);
  const [id, setId] = useState(''),
    [busy, setBusy] = useState(false),
    [error, setError] = useState('');
  const selected = id || list.data?.[0]?.id;
  const detail = useResource<Header & { report: Inventory | null }>(
    selected ? base + '/' + selected : null,
  );
  const row = selected && detail.data?.id === selected ? detail.data : undefined;
  const c = row?.report?.containers.find((c) => c.id === instance);
  async function collect() {
    setBusy(true);
    setError('');
    try {
      const r = await post<Header>(base, {});
      setId(r.id);
      await list.reload();
    } catch (e) {
      setError(message(e));
    } finally {
      setBusy(false);
    }
  }
  return (
    <Modal title={instance ? '容器挂载' : 'Docker 挂载盘点'} onClose={close} busy={busy} wide>
      <div className="form-body">
        <div className="row-actions">
          {canEdit && (
            <button
              type="button"
              className="button primary"
              disabled={busy}
              onClick={() => void collect()}
            >
              {busy ? '正在采集' : '采集挂载清单'}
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
            刷新报告
          </button>
        </div>
        <ErrorBanner error={error || list.error || detail.error} />
        {list.loading && <Loading />}
        {list.data && !list.data.length && <p>尚无盘点报告。</p>}
        {!!list.data?.length && (
          <label>
            最近盘点{' '}
            <select value={selected ?? ''} onChange={(e) => setId(e.target.value)}>
              {list.data.map((r) => (
                <option key={r.id} value={r.id}>
                  {formatTime(r.startedAt)} · {status[r.status]}
                </option>
              ))}
            </select>
          </label>
        )}
        {row && (
          <>
            <p>
              {row.serverName} · {formatTime(row.startedAt)} 起 · {status[row.status]}
              {row.finishedAt ? ' · ' + formatTime(row.finishedAt) + ' 结束' : ''}
            </p>
            {row.report ? (
              <>
                <p>引擎 {row.report.engine}</p>
                {!!row.report.notes.length && (
                  <p>{row.report.notes.map((n) => notes[n]).join('；')}</p>
                )}
                {instance ? (
                  c ? (
                    <ContainerMounts c={c} />
                  ) : (
                    <p>本次报告没有取得该容器记录。</p>
                  )
                ) : (
                  <Sources host={host} report={row.report} />
                )}
              </>
            ) : (
              row.status === 'FAILED' && (
                <p>未取得挂载元数据，请核对 SSH、Python 3 和 Docker 本地套接字。</p>
              )
            )}
          </>
        )}
      </div>
    </Modal>
  );
}
