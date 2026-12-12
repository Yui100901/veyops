import { MediaPreview } from './MediaPreview';
import { useState, type FormEvent } from 'react';
import { api, formatTime, message, post, useResource, apiResponse } from '../../api';
import { ErrorBanner, Field, PageHeader, Section, RefreshButton } from '../../components';
import type { Server, User } from '../../models';
const base = '/app-transfers';
type Mount = { kind: string; source: string; target: string; rw: boolean };
type Volume = {
  name: string;
  driver: string;
  copyable: boolean;
  writers: string[];
  consumers?: { name: string; state: string; writable: boolean }[];
  estimatedBytes?: number;
  archive?: { bytes: number };
  tree?: { files: number; bytes: number; digest: string };
};
type PublishedPort = { port: string; ip: string; host: string };
type Summary = {
  containers: { name: string; image: string; mounts: Mount[]; ports: PublishedPort[] }[];
  networks: { name: string }[];
  volumes: Volume[];
  images: { id: string; archive?: { bytes: number } }[];
};
type Package = { id: string; name: string; signature: string; bytes: number };
type Preview = {
  id: string | null;
  blocks: string[];
  warnings?: string[];
  platform?: string;
  actions?: { kind: string; name: string; action: string }[];
  source?: Summary;
  volumeOptions?: string[];
  bindOptions?: string[];
};
const labels: Record<string, string> = {
  PENDING: '排队中',
  RUNNING: '运行中',
  SUCCESS: '完成',
  FAILED: '失败',
  NEEDS_ATTENTION: '待核查',
  CANCELLED: '已取消',
  TIMED_OUT: '超时',
  VERIFIED: '已校验',
  EXPORTED: '已导出',
  REFERENCE: '仅引用',
  COPYING: '复制中',
  NOT_COPIED: '未复制',
  EXTERNAL: '外部提供',
  CONFIG_ONLY: '仅配置',
  EMPTY: '已核验空卷',
  UNVERIFIED: '未通过校验',
  UNKNOWN: '状态未知',
  READY: '就绪',
  CREATED: '已创建',
  CLEANED: '已清理',
  volume: '卷',
  image: '镜像',
  container: '容器',
  network: '网络',
  port: '发布端口',
};
function toggle(items: string[], id: string) {
  return items.includes(id) ? items.filter((x) => x !== id) : [...items, id];
}
function ServerChoice({
  servers,
  value,
  change,
  label,
}: {
  servers: Server[];
  value: string;
  change: (id: string) => void;
  label: string;
}) {
  return (
    <Field label={label}>
      <select required value={value} onChange={(e) => change(e.target.value)}>
        <option value="">选择服务器</option>
        {servers.map((s) => (
          <option key={s.id} value={s.id}>
            {s.name} · {s.host}
          </option>
        ))}
      </select>
    </Field>
  );
}
function PackageChoice({
  items,
  value,
  change,
}: {
  items: Package[];
  value: string;
  change: (id: string) => void;
}) {
  return (
    <Field label="应用备份包">
      <select value={value} required onChange={(e) => change(e.target.value)}>
        <option value="">选择备份包</option>
        {items.map((p) => (
          <option key={p.id} value={p.id}>
            {p.name} · {Math.ceil(p.bytes / 1024)} KiB · {p.id.slice(0, 8)}
          </option>
        ))}
      </select>
    </Field>
  );
}
function review(p: Preview) {
  return (
    <div aria-label="预检结果" aria-live="polite">
      {p.platform && <p>目标平台 {p.platform}</p>}
      {p.source && (
        <>
          <p>
            {p.source.containers.length} 个容器，{p.source.images.length}{' '}
            个镜像。容器可写层需单独备份。
          </p>
          {p.source.containers.map((c) => (
            <div key={c.name}>
              <strong>{c.name}</strong>
              {c.mounts.map((m) => (
                <p key={m.target}>
                  <code>{m.target}</code> · {m.kind} · {m.rw ? '可写' : '只读'} ·{' '}
                  {m.kind === 'tmpfs'
                    ? '临时，不迁移'
                    : m.kind === 'bind' || m.kind === 'anonymous'
                      ? '外部提供并映射'
                      : m.source}
                </p>
              ))}
            </div>
          ))}
          {p.source.volumes.map((v) => (
            <p key={v.name}>
              {v.name} · {v.driver} · {v.copyable ? '支持文件复制' : '仅支持映射'} ·{' '}
              {v.estimatedBytes == null ? '大小未知' : v.estimatedBytes + ' 字节'} ·{' '}
              {v.writers.length ? '写入方 ' + v.writers.join('、') : '当前无运行中写入方'}{' '}
              {v.consumers
                ?.map((c) => c.name + ' (' + (c.writable ? '可写' : '只读') + ' · ' + c.state + ')')
                .join('、')}
            </p>
          ))}
        </>
      )}
      {p.actions && (
        <ul>
          {p.actions.map((a) => (
            <li key={a.kind + a.name}>
              {labels[a.kind]} <code>{a.name}</code> · {a.action}
            </li>
          ))}
        </ul>
      )}
      {p.warnings?.map((w) => (
        <p key={w}>{w}</p>
      ))}
      {p.blocks.map((b) => (
        <p role="alert" key={b}>
          {b}
        </p>
      ))}
    </div>
  );
}
function TransferForm({
  kind,
  servers,
  packages,
  initial,
  queued,
}: {
  kind: 'BACKUP' | 'RESTORE';
  servers: Server[];
  packages: Package[];
  initial: string;
  queued: () => void;
}) {
  const [server, setServer] = useState(initial),
    [pkg, setPkg] = useState(''),
    [name, setName] = useState(''),
    [ids, setIds] = useState<string[]>([]),
    [volumes, setVolumes] = useState<string[]>([]),
    [offline, setOffline] = useState(true),
    [quiet, setQuiet] = useState(false),
    [start, setStart] = useState(false),
    [empty, setEmpty] = useState(false),
    [prefix, setPrefix] = useState(''),
    [portMap, setPortMap] = useState<Record<string, { ip: string; host: string }>>({}),
    [networkMap, setNetworkMap] = useState<Record<string, string>>({}),
    [vmap, setVmap] = useState<Record<string, string>>({}),
    [bmap, setBmap] = useState<Record<string, string>>({}),
    [choices, setChoices] = useState<{ vol: string[]; bind: string[] }>({ vol: [], bind: [] }),
    [preview, setPreview] = useState<Preview>(),
    [task, setTask] = useState(''),
    [busy, setBusy] = useState(false),
    [error, setError] = useState('');
  const [reference, setReference] = useState('');
  const backup = kind === 'BACKUP';
  const src = useResource<
    { id: string; name: string; state: string; mounts: { type: string; name?: string }[] }[]
  >(backup && server ? base + '/servers/' + server + '/containers' : null);
  const pack = useResource<Package & { summary: Summary }>(
    !backup && pkg ? base + '/packages/' + pkg : null,
  );
  const eligible = [
    ...new Set(
      (src.data ?? [])
        .filter((c) => ids.includes(c.id))
        .flatMap((c) =>
          (c.mounts ?? []).flatMap((m) => (m.type === 'volume' && m.name ? [m.name] : [])),
        ),
    ),
  ];
  const binds = [
    ...new Set(
      pack.data?.summary.containers.flatMap((c) =>
        c.mounts.filter((m) => m.kind === 'bind').map((m) => m.source),
      ) ?? [],
    ),
  ];
  function invalidate() {
    setPreview(undefined);
    setTask('');
    setError('');
  }
  function mappings() {
    setPortMap({});
    setNetworkMap({});
    setVmap({});
    setBmap({});
    setChoices({ vol: [], bind: [] });
  }
  async function run(confirm = false) {
    setBusy(true);
    setError('');
    try {
      if (confirm && preview?.id) {
        const r = await post<{ taskId: string }>(base + '/plans/' + preview.id + '/confirm');
        setPreview(undefined);
        setTask(r.taskId);
        queued();
      } else {
        const p = await post<Preview>(
          base + '/servers/' + server + (backup ? '/backup-preview' : '/restore-preview'),
          backup
            ? {
                name,
                ids,
                volumes: volumes.filter((v) => eligible.includes(v)),
                offline,
                quiesced: quiet,
              }
            : {
                packageId: pkg,
                prefix,
                start,
                empty,
                networkMap,
                portMap,
                volumeMap: vmap,
                bindMap: bmap,
              },
        );
        setPreview(p);
        setChoices({ vol: p.volumeOptions ?? [], bind: p.bindOptions ?? [] });
      }
    } catch (e) {
      setError(message(e));
    } finally {
      setBusy(false);
    }
  }
  function mapping(map: Record<string, string>, key: string, v: string) {
    const next = { ...map };
    if (v) next[key] = v;
    else delete next[key];
    return next;
  }
  return (
    <form
      onChange={invalidate}
      onSubmit={(e) => {
        e.preventDefault();
        void run();
      }}
    >
      <fieldset className="form-grid" disabled={busy}>
        <ServerChoice
          label={backup ? '源服务器' : '目标服务器'}
          servers={servers}
          value={server}
          change={(v) => {
            setServer(v);
            setIds([]);
            setVolumes([]);
            mappings();
          }}
        />
        {backup ? (
          <>
            <Field label="备份包名称">
              <input
                required
                maxLength={100}
                value={name}
                onChange={(e) => setName(e.target.value)}
              />
            </Field>
            {server && (
              <fieldset>
                <legend>应用容器</legend>
                {src.data?.map((c) => (
                  <label key={c.id}>
                    <input
                      type="checkbox"
                      checked={ids.includes(c.id)}
                      onChange={() => setIds(toggle(ids, c.id))}
                    />
                    {c.name} · {c.state}
                  </label>
                ))}
              </fieldset>
            )}
            <label>
              <input
                type="checkbox"
                checked={offline}
                onChange={(e) => setOffline(e.target.checked)}
              />
              包含离线镜像
            </label>
            {!!eligible.length && (
              <fieldset>
                <legend>包含卷文件</legend>
                {eligible.map((v) => (
                  <label key={v}>
                    <input
                      type="checkbox"
                      checked={volumes.includes(v)}
                      onChange={() => setVolumes(toggle(volumes, v))}
                    />
                    {v}
                  </label>
                ))}
                <p>未勾选的卷仅登记配置。数据库可先在服务保护中生成应用级备份。</p>
              </fieldset>
            )}
            {volumes.some((v) => eligible.includes(v)) && (
              <label>
                <input
                  type="checkbox"
                  checked={quiet}
                  onChange={(e) => setQuiet(e.target.checked)}
                />
                已安排停写窗口，卷文件在备份期间不会被修改
              </label>
            )}
          </>
        ) : (
          <>
            <PackageChoice
              items={packages}
              value={pkg}
              change={(v) => {
                setPkg(v);
                setReference('');
                mappings();
              }}
            />
            {pack.data && <p>文件按 SHA-256 校验 · 签名状态 {pack.data.signature}</p>}
            {pkg && (
              <div>
                <button
                  type="button"
                  className="button secondary small"
                  onClick={async () => {
                    try {
                      setReference(
                        (await api<{ text: string }>(base + '/packages/' + pkg + '/compose')).text,
                      );
                    } catch (e) {
                      setError(message(e));
                    }
                  }}
                >
                  查看脱敏 Compose 参考稿
                </button>
                {reference && <pre>{reference}</pre>}
              </div>
            )}
            <Field label="目标容器名前缀（选填）">
              <input value={prefix} maxLength={31} onChange={(e) => setPrefix(e.target.value)} />
            </Field>
            {pack.data?.summary.networks
              ?.filter((n) => !['bridge', 'host', 'none', 'default'].includes(n.name))
              .map((n) => (
                <Field key={n.name} label={'目标网络 · ' + n.name}>
                  <input
                    placeholder={n.name}
                    maxLength={126}
                    value={Object.hasOwn(networkMap, n.name) ? networkMap[n.name] : ''}
                    onChange={(e) => setNetworkMap(mapping(networkMap, n.name, e.target.value))}
                  />
                </Field>
              ))}
            {pack.data?.summary.containers.flatMap((c) =>
              (c.ports ?? []).map((p) => {
                const key = [c.name, p.port, p.ip, p.host].join('/');
                const value = portMap[key] ?? p;
                const label =
                  c.name + ' · ' + p.port + '（源 ' + (p.ip || '*') + ':' + p.host + '）';
                return (
                  <div key={key}>
                    <Field label={'目标监听地址 · ' + label}>
                      <input
                        value={value.ip}
                        placeholder="所有地址"
                        onChange={(e) =>
                          setPortMap({
                            ...portMap,
                            [key]: { ip: e.target.value, host: value.host },
                          })
                        }
                      />
                    </Field>
                    <Field label={'目标宿主端口 · ' + label}>
                      <input
                        type="number"
                        required
                        min={1}
                        max={65535}
                        value={value.host}
                        onChange={(e) =>
                          setPortMap({ ...portMap, [key]: { ip: value.ip, host: e.target.value } })
                        }
                      />
                    </Field>
                  </div>
                );
              }),
            )}
            {pack.data?.summary.volumes.map((v) => (
              <div key={v.name}>
                {v.archive ? (
                  <p>
                    {v.name} · {v.tree?.files} 个文件 / {v.tree?.bytes} 字节，将恢复到独立新卷。
                  </p>
                ) : (
                  <Field label={'仅卷元数据，无可恢复的数据 · ' + v.name}>
                    <select
                      value={vmap[v.name] || ''}
                      onChange={(e) => setVmap(mapping(vmap, v.name, e.target.value))}
                    >
                      <option value="">待映射（预检读取目标卷）</option>
                      {choices.vol.map((n) => (
                        <option key={n}>{n}</option>
                      ))}
                    </select>
                  </Field>
                )}
              </div>
            ))}
            {binds.map((path) => (
              <Field label={'bind 映射 · ' + path} key={path}>
                <select
                  value={bmap[path] || ''}
                  onChange={(e) => setBmap(mapping(bmap, path, e.target.value))}
                >
                  <option value="">预检后选择目标已使用的业务目录</option>
                  {choices.bind.map((n) => (
                    <option key={n}>{n}</option>
                  ))}
                </select>
              </Field>
            ))}
            <label>
              <input type="checkbox" checked={empty} onChange={(e) => setEmpty(e.target.checked)} />
              允许缺少文件的本地命名卷仅恢复配置并创建新空卷
            </label>
            <label>
              <input type="checkbox" checked={start} onChange={(e) => setStart(e.target.checked)} />
              在目标端启动源端原本运行的容器并核验健康
            </label>
          </>
        )}
      </fieldset>
      <ErrorBanner error={error || src.error || pack.error} />
      <button
        type="submit"
        className="button secondary"
        disabled={busy || !server || (backup ? !ids.length : !pkg)}
      >
        {busy ? '处理中…' : '检查迁移条件'}
      </button>
      {preview && review(preview)}
      {preview?.id && (
        <button
          type="button"
          disabled={busy}
          className="button primary"
          onClick={() => void run(true)}
        >
          {backup ? '确认创建备份包' : '确认在目标端恢复'}
        </button>
      )}
      {task && (
        <p role="status">
          任务已提交。 <a href={'#/tasks/' + task}>查看任务日志</a>
        </p>
      )}
    </form>
  );
}
function Portable({
  items,
  servers,
  updated,
}: {
  items: Package[];
  servers: Server[];
  updated: () => void;
}) {
  const [id, setId] = useState(''),
    [key, setKey] = useState(''),
    [file, setFile] = useState<File>(),
    [busy, setBusy] = useState(false),
    [error, setError] = useState(''),
    [notice, setNotice] = useState('');
  async function upload(e: FormEvent) {
    e.preventDefault();
    if (!file) return;
    setBusy(true);
    setError('');
    try {
      await apiResponse(base + '/packages/import', {
        method: 'POST',
        headers: { 'Content-Type': 'application/octet-stream', 'x-veyops-recovery-key': key },
        body: file,
      });
      setNotice('导入完成，备份包已可用于恢复');
      updated();
    } catch (e) {
      setError(message(e));
    } finally {
      setBusy(false);
    }
  }
  return (
    <Section title="离线导入与导出">
      <MediaPreview servers={servers} updated={updated} />
      <p>备份包包含原始应用配置和所选数据。请单独保管恢复密钥；导入时需要同一密钥。</p>
      <Field label="恢复密钥">
        <input
          type="password"
          autoComplete="off"
          value={key}
          onChange={(e) => setKey(e.target.value.trim())}
        />
      </Field>
      <button
        type="button"
        className="button secondary small"
        onClick={async () => {
          try {
            const k = Array.from(crypto.getRandomValues(new Uint8Array(32)), (n) =>
              n.toString(16).padStart(2, '0'),
            ).join('');
            await navigator.clipboard.writeText(k);
            setKey(k);
            setNotice('新密钥已复制，请保存后导出。');
          } catch {
            setError('请手动填入离线生成的 64 位十六进制随机密钥，或在 HTTPS 下启用剪贴板。');
          }
        }}
      >
        生成并复制新密钥
      </button>
      <PackageChoice items={items} value={id} change={setId} />
      <button
        type="button"
        className="button secondary"
        disabled={busy || !id || !/^[a-f0-9]{64}$/.test(key)}
        onClick={async () => {
          setBusy(true);
          try {
            const { ticket } = await post<{ ticket: string }>(
              base + '/packages/' + id + '/export',
              { key },
            );
            const a = document.createElement('a');
            a.href = '/api/v1' + base + '/packages/' + id + '/download/' + ticket;
            a.download = id + '.veyapp';
            a.click();
          } catch (e) {
            setError(message(e));
          } finally {
            setBusy(false);
          }
        }}
      >
        下载加密包
      </button>
      <form onSubmit={upload}>
        <Field label="导入 .veyapp 备份包">
          <input
            type="file"
            required
            accept=".veyapp"
            onChange={(e) => setFile(e.target.files?.[0])}
          />
        </Field>
        <button
          className="button secondary"
          disabled={busy || !file || !/^[a-f0-9]{64}$/.test(key)}
        >
          校验并导入
        </button>
      </form>
      <ErrorBanner error={error} />
      <p role="status">{notice}</p>
    </Section>
  );
}
type Row = {
  id: string;
  kind: string;
  taskId: string;
  status: string;
  createdAt: number;
  error?: string;
};
function TaskItems({ row, done }: { row: Row; done: () => void }) {
  const records = useResource<{ kind: string; name: string; detail: string; status: string }[]>(
    base + '/tasks/' + row.id + '/items',
    ['PENDING', 'RUNNING'].includes(row.status) ? 3000 : 0,
  );
  const [error, setError] = useState('');
  const [preview, setPreview] = useState<Preview>();
  const [queued, setQueued] = useState('');
  const [busy, setBusy] = useState(false);
  const failed = ['FAILED', 'PARTIAL_FAILED', 'NEEDS_ATTENTION', 'CANCELLED', 'TIMED_OUT'].includes(
    row.status,
  );
  async function retry() {
    setBusy(true);
    setError('');
    try {
      if (preview?.id) {
        const result = await post<{ taskId: string }>(base + '/plans/' + preview.id + '/confirm');
        setQueued(result.taskId);
        setPreview(undefined);
        done();
      } else {
        setPreview(await post<Preview>(base + '/tasks/' + row.id + '/retry-preview'));
      }
    } catch (e) {
      setPreview(undefined);
      setError(message(e));
    } finally {
      setBusy(false);
    }
  }
  return (
    <div>
      <ul>
        {records.data?.map((r) => (
          <li key={r.kind + r.name}>
            {labels[r.kind]} <code>{r.name}</code> ·{' '}
            {r.status === 'COPYING' &&
            !['PENDING', 'RUNNING', 'CANCEL_REQUESTED'].includes(row.status)
              ? '状态未知'
              : labels[r.status] || r.status}{' '}
            {r.detail}
          </li>
        ))}
      </ul>
      <ErrorBanner error={error || records.error} />
      {preview && review(preview)}
      {queued && <a href={'#/tasks/' + queued}>查看重试任务</a>}
      {failed && row.kind === 'RESTORE' && !queued && (
        <button className="button secondary small" disabled={busy} onClick={retry}>
          {preview?.id ? '确认重试预检中的恢复项' : '重新核对可恢复项'}
        </button>
      )}
      {failed && (
        <button
          className="button secondary small"
          onClick={async () => {
            try {
              setPreview(undefined);
              await post(base + '/tasks/' + row.id + '/cleanup');
              void records.reload();
              done();
            } catch (e) {
              setError(message(e));
            }
          }}
        >
          重新清理本任务候选资源
        </button>
      )}
    </div>
  );
}
export default function AppTransfers({
  user,
  initial,
  taskId = '',
}: {
  user: User;
  initial: string;
  taskId?: string;
}) {
  const [tab, setTab] = useState<'BACKUP' | 'RESTORE' | 'PORTABLE'>('BACKUP'),
    [selected, setSelected] = useState(taskId);
  const servers = useResource<Server[]>('/servers'),
    packages = useResource<Package[]>(base + '/packages'),
    tasks = useResource<Row[]>(
      base + '/tasks' + (taskId ? '?taskId=' + encodeURIComponent(taskId) : ''),
      5000,
    );
  const refresh = () => {
    void packages.reload();
    void tasks.reload();
  };
  return (
    <div className="workbench-stack">
      <PageHeader
        title="应用备份与迁移"
        description="选择容器生成备份包，在目标服务器预检并恢复。"
        action={
          <a href="#/images" className="button secondary">
            返回镜像管理
          </a>
        }
      />
      <div className="row-actions">
        {(
          [
            ['BACKUP', '创建备份'],
            ['RESTORE', '跨机恢复'],
            ...(user.role === 'ADMIN' ? [['PORTABLE', '离线包']] : []),
          ] as const
        ).map(([k, n]) => (
          <button
            key={k}
            type="button"
            className={'button ' + (tab === k ? 'primary' : 'secondary')}
            onClick={() => {
              setTab(k as typeof tab);
              refresh();
            }}
          >
            {n}
          </button>
        ))}
      </div>
      <ErrorBanner error={servers.error || packages.error || tasks.error} />
      {tab === 'PORTABLE' ? (
        <Portable items={packages.data ?? []} servers={servers.data ?? []} updated={refresh} />
      ) : (
        <Section title={tab === 'BACKUP' ? '备份来源' : '恢复目标'}>
          <TransferForm
            key={tab}
            kind={tab}
            servers={servers.data ?? []}
            packages={packages.data ?? []}
            initial={tab === 'BACKUP' ? initial : ''}
            queued={refresh}
          />
        </Section>
      )}
      <Section title="迁移任务" action={<RefreshButton onClick={refresh} />}>
        {tasks.data?.length ? (
          <ul>
            {tasks.data.map((r) => (
              <li key={r.id}>
                <a href={'#/tasks/' + r.taskId}>{r.kind === 'BACKUP' ? '应用备份' : '跨机恢复'}</a>{' '}
                · {formatTime(r.createdAt)} · {labels[r.status] || r.status}{' '}
                <button
                  className="button secondary small"
                  onClick={() => setSelected(selected === r.taskId ? '' : r.taskId)}
                >
                  资源明细
                </button>
                {r.error && <p>{r.error}</p>}
                {selected === r.taskId && <TaskItems row={r} done={refresh} />}
              </li>
            ))}
          </ul>
        ) : (
          <p>暂无迁移任务。</p>
        )}
      </Section>
    </div>
  );
}
