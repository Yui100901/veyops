import { useState } from 'react';
import { formatTime, message, post, useResource } from '../../api';
import { ErrorBanner, Field, PageHeader, Section } from '../../components';
import { GroupedTargetPicker, useBatchTargetResources } from '../operations/CompactTargetPicker';
import type { TargetSelection } from '../operations/BatchTargets';
import type { User } from '../../models';
type Kind = 'SYNC' | 'EXPORT' | 'CLEAN';
type Item = {
  id: string;
  name: string;
  item_kind: string;
  server_id: string;
  status: string;
  message: string;
  task_id?: string;
  taskStatus?: string;
  canRecheck?: boolean;
  digest?: string;
  resource?: {
    identity?: string;
    observedAt?: number;
    refs?: string[];
    tags?: string[];
    bytes?: number | null;
    releasable?: number | null;
    index?: string;
    manifest?: string;
    config?: string;
    sourceAddress?: string;
    targetAddress?: string;
    dest?: { repository: string; tag: string };
    images?: { reference: string; id: string; platform: string; sources: string[] }[];
  };
};
type Batch = { id: string; kind: Kind; attempt: number; expiresAt: number; items: Item[] };
const kinds = { SYNC: '批量同步', EXPORT: '离线镜像集', CLEAN: '闲置资源回收' };
const names: Record<string, string> = {
  READY: '待确认',
  PROTECTED: '受保护',
  BLOCKED: '预检阻断',
  QUEUED: '排队中',
  RUNNING: '执行中',
  DONE: '已完成',
  FAILED: '失败',
  UNKNOWN: '状态未知',
  ABSENT: '复查已不存在',
  PRESENT: '复查仍存在',
  CHANGED: '资源身份已变化',
  SKIPPED: '已跳过',
};
export default function DockerFleet({ user, initial }: { user: User; initial: string }) {
  const [kind, setKind] = useState<Kind>('SYNC'),
    [selection, setSelection] = useState<TargetSelection>({ serverIds: initial ? [initial] : [] }),
    [refs, setRefs] = useState(''),
    [platform, setPlatform] = useState('linux/amd64'),
    [prefix, setPrefix] = useState(''),
    [src, setSrc] = useState(''),
    [dest, setDest] = useState(''),
    [replace, setReplace] = useState(false),
    [separate, setSeparate] = useState(false),
    [batch, setBatch] = useState(''),
    [chosen, setChosen] = useState<string[]>([]),
    [volumes, setVolumes] = useState(false),
    [busy, setBusy] = useState(false),
    [error, setError] = useState(''),
    [notice, setNotice] = useState('');
  const { servers, groups } = useBatchTargetResources(true),
    registries = useResource<{ id: string; name: string }[]>('/registries'),
    history =
      useResource<{ id: string; kind: Kind; created_at: number; attempt: number }[]>(
        '/docker-fleet',
      ),
    result = useResource<Batch>(batch ? '/docker-fleet/' + batch : null, 4000);
  const b = result.data?.id === batch ? result.data : null;
  function reset() {
    setNotice('');
    setBatch('');
    setChosen([]);
    setVolumes(false);
    setError('');
  }
  async function preview() {
    setBusy(true);
    reset();
    try {
      const p = await post<Batch>('/docker-fleet/preview', {
        kind,
        servers: selection.serverIds ?? [],
        refs:
          kind === 'CLEAN'
            ? []
            : refs
                .split(/\r?\n/)
                .map((v) => v.trim())
                .filter(Boolean),
        platform,
        prefix,
        replace,
        separate,
        ...(src && { sourceRegistry: src }),
        ...(dest && { targetRegistry: dest }),
      });
      setBatch(p.id);
      await history.reload();
    } catch (e) {
      setError(message(e));
    } finally {
      setBusy(false);
    }
  }
  const active = (i: Item) => !!i.task_id && ['QUEUED', 'RUNNING'].includes(i.status);
  const eligible = (i: Item) =>
    !!b &&
    (b.attempt === 0 ? i.status === 'READY' : b.kind !== 'CLEAN' && !!i.task_id && !active(i));
  const failed =
    b?.items.filter((i) => eligible(i) && ['FAILED', 'UNKNOWN'].includes(i.status)) ?? [];
  async function confirm(failedOnly = false) {
    if (!b) return;
    setBusy(true);
    setError('');
    try {
      await post('/docker-fleet/' + b.id + '/confirm', {
        attempt: b.attempt,
        items: failedOnly ? failed.map((i) => i.id) : chosen,
        failedOnly,
        volumes,
      });
      setChosen([]);
      setVolumes(false);
      await result.reload();
      await history.reload();
    } catch (e) {
      setError(message(e));
    } finally {
      setBusy(false);
    }
  }
  const regOptions = registries.data?.map((r) => (
    <option value={r.id} key={r.id}>
      {r.name}
    </option>
  ));
  return (
    <div className="workbench-stack">
      <PageHeader
        title="Docker 批量作业"
        description=""
        action={
          <a href="#/images" className="button secondary">
            返回镜像管理
          </a>
        }
      />
      <Section title="新作业">
        <form
          onChange={reset}
          onSubmit={(e) => {
            e.preventDefault();
            void preview();
          }}
        >
          <fieldset disabled={busy} className="form-grid">
            <Field label="操作">
              <select value={kind} onChange={(e) => setKind(e.target.value as Kind)}>
                {Object.entries(kinds).map(([k, v]) => (
                  <option key={k} value={k}>
                    {v}
                  </option>
                ))}
              </select>
            </Field>
            <GroupedTargetPicker
              label="目标服务器"
              servers={servers.data ?? []}
              groups={groups.data ?? []}
              selection={selection}
              onChange={(v) => {
                reset();
                setSelection(v);
              }}
              maxServers={20}
              fixedServers
            />
            {kind === 'SYNC' && (
              <>
                <Field label="源 Registry">
                  <select required value={src} onChange={(e) => setSrc(e.target.value)}>
                    <option value="">选择源仓库</option>
                    {regOptions}
                  </select>
                </Field>
                <Field label="目标 Registry">
                  <select value={dest} onChange={(e) => setDest(e.target.value)}>
                    <option value="">仅分发到所选服务器</option>
                    {regOptions}
                  </select>
                </Field>
                <Field label="同步平台">
                  <input required value={platform} onChange={(e) => setPlatform(e.target.value)} />
                </Field>
                <Field label="目标库名前缀（选填）">
                  <input value={prefix} onChange={(e) => setPrefix(e.target.value)} />
                </Field>
                <label>
                  <input
                    type="checkbox"
                    checked={replace}
                    onChange={(e) => setReplace(e.target.checked)}
                  />
                  允许覆盖预检中观察到的目标标签
                </label>
              </>
            )}
            {kind !== 'CLEAN' && (
              <Field
                label={kind === 'SYNC' ? '源库路径和标签，每行一个' : '本机镜像标签，每行一个'}
              >
                <textarea
                  required
                  value={refs}
                  onChange={(e) => setRefs(e.target.value)}
                  placeholder={kind === 'SYNC' ? 'team/api:v1' : 'registry.example.com/team/api:v1'}
                />
              </Field>
            )}
            {kind === 'EXPORT' && (
              <>
                <label>
                  <input
                    type="checkbox"
                    checked={separate}
                    onChange={(e) => setSeparate(e.target.checked)}
                  />
                  每个镜像单独导出
                </label>
                <p>
                  导出 gzip 压缩的
                  Docker-save；在目标服务器的镜像清单选择「导入镜像」可预检并导入整包。
                </p>
              </>
            )}
          </fieldset>
          <button className="button secondary" disabled={busy || !selection.serverIds?.length}>
            生成只读预览
          </button>
        </form>
      </Section>
      {notice && <p role="status">{notice}</p>}
      <ErrorBanner error={error || result.error || history.error || registries.error} />
      <Section title="最近批次">
        <select
          aria-label="查看批次"
          value={batch}
          onChange={(e) => {
            reset();
            setBatch(e.target.value);
          }}
        >
          <option value="">选择批次</option>
          {history.data?.map((p) => (
            <option value={p.id} key={p.id}>
              {kinds[p.kind]} · {formatTime(p.created_at)} · {p.id.slice(0, 8)}
            </option>
          ))}
        </select>
      </Section>
      {b && (
        <Section title={kinds[b.kind] + ' · 逐项结果'}>
          <div className="workbench-actions">
            <button
              className="button secondary small"
              disabled={busy || b.kind === 'CLEAN'}
              onClick={() =>
                setChosen(
                  b.items
                    .filter(eligible)
                    .slice(0, 120)
                    .map((i) => i.id),
                )
              }
            >
              选择可执行项
            </button>
            <span>{chosen.length} 项已选</span>
            {b.attempt > 0 && b.kind !== 'CLEAN' && (
              <button
                className="button secondary small"
                disabled={busy || b.items.some(active) || !failed.length || failed.length > 120}
                onClick={() => void confirm(true)}
              >
                重试失败或状态未知项（{failed.length}）
              </button>
            )}
          </div>
          {[...new Set(b.items.map((i) => i.server_id))].map((id) => (
            <div key={id}>
              <h3>{servers.data?.find((s) => s.id === id)?.name ?? id}</h3>
              <ul>
                {b.items
                  .filter((i) => i.server_id === id)
                  .map((i) => (
                    <li key={i.id}>
                      <label>
                        <input
                          type="checkbox"
                          disabled={
                            !eligible(i) || busy || (b.kind === 'CLEAN' && user.role !== 'ADMIN')
                          }
                          checked={chosen.includes(i.id)}
                          onChange={() => {
                            setVolumes(false);
                            setChosen(
                              chosen.includes(i.id)
                                ? chosen.filter((x) => x !== i.id)
                                : [...chosen, i.id],
                            );
                          }}
                        />{' '}
                        {i.name}
                      </label>{' '}
                      · {names[i.status] || i.status} · {i.message}
                      {i.resource && (
                        <details>
                          <summary>资源与引用</summary>
                          {i.resource.tags?.length ? <p>{i.resource.tags.join('、')}</p> : null}
                          {i.resource.identity && (
                            <p>
                              {i.resource.observedAt && (
                                <>预检时间 {formatTime(i.resource.observedAt)} · </>
                              )}
                              观测用量 {i.resource.bytes ?? '未知'} B · 预计可释放{' '}
                              {i.resource.releasable ?? '未知'} B
                            </p>
                          )}
                          {i.resource.manifest && (
                            <p>
                              来源 {i.resource.sourceAddress} · 平台清单{' '}
                              <code>{i.resource.manifest}</code> · 目标 {i.resource.targetAddress}/
                              {i.resource.dest?.repository}:{i.resource.dest?.tag}
                            </p>
                          )}
                          {i.resource.images?.map((x) => (
                            <p key={x.reference}>
                              {x.reference} · {x.platform} · {x.id} {x.sources.join('、')}
                            </p>
                          ))}
                          {i.digest && <code>{i.digest}</code>}
                        </details>
                      )}
                      {i.task_id && <a href={'#/tasks/' + i.task_id}>任务日志</a>}{' '}
                      {i.canRecheck && (
                        <button
                          className="button secondary small"
                          disabled={busy}
                          onClick={async () => {
                            setBusy(true);
                            setError('');
                            try {
                              await post('/docker-fleet/items/' + i.id + '/recheck', {});
                              await result.reload();
                            } catch (e) {
                              setError(message(e));
                            } finally {
                              setBusy(false);
                            }
                          }}
                        >
                          复查资源现状
                        </button>
                      )}
                      {i.item_kind === 'set' &&
                        i.status === 'DONE' &&
                        i.taskStatus === 'SUCCESS' && (
                          <a href={'/api/v1/docker-fleet/items/' + i.id + '/download'}>
                            下载镜像集
                          </a>
                        )}
                      {b.kind === 'CLEAN' && user.role === 'ADMIN' && i.resource?.identity && (
                        <button
                          className="button secondary small"
                          disabled={busy}
                          onClick={async () => {
                            setBusy(true);
                            try {
                              await post('/docker-fleet/items/' + i.id + '/protect', {
                                pin: !i.resource?.refs?.includes('人工保护'),
                              });
                              reset();
                              setNotice('人工保护已更新。请为要操作的服务器重新生成预览。');
                            } catch (e) {
                              setError(message(e));
                            } finally {
                              setBusy(false);
                            }
                          }}
                        >
                          {i.resource.refs?.includes('人工保护') ? '解除人工保护' : '人工保护'}
                        </button>
                      )}
                    </li>
                  ))}
              </ul>
            </div>
          ))}
          {b.items.some((i) => i.item_kind === 'volume' && chosen.includes(i.id)) && (
            <label>
              <input
                type="checkbox"
                checked={volumes}
                onChange={(e) => setVolumes(e.target.checked)}
              />
              确认永久删除已勾选卷及其文件
            </label>
          )}
          <button
            className="button primary"
            disabled={
              busy ||
              !chosen.length ||
              chosen.length > 120 ||
              b.items.some(active) ||
              (b.kind === 'CLEAN' && (user.role !== 'ADMIN' || b.attempt > 0)) ||
              (!volumes && b.items.some((i) => i.item_kind === 'volume' && chosen.includes(i.id)))
            }
            onClick={() => void confirm()}
          >
            {b.attempt
              ? '复核并续跑所选项'
              : b.kind === 'CLEAN'
                ? '确认回收所选资源'
                : '确认执行所选项'}
          </button>
        </Section>
      )}
    </div>
  );
}
