import { useEffect, useRef, useState } from 'react';
import { ChevronRight, History, Network, ScanSearch } from 'lucide-react';
import { api, formatTime, message, post, useResource } from '../../api';
import { ErrorBanner, Loading, PageHeader, RefreshButton } from '../../components';
import { refreshModules } from '../../modules';
import { ModuleImpact, type Selection } from './ModuleImpact';
import {
  changing,
  descriptions,
  label,
  names,
  stateOf,
  type Definition,
  type Impact,
  type Intent,
  type Management,
} from './model';
import './modules.css';

function Badge({ value }: { value: string }) {
  return (
    <span className="mod-badge" data-state={value}>
      {names[value] ?? value}
    </span>
  );
}
function ChangeStatus({ data, view }: { data: Management; view: (revision: number) => void }) {
  const { current: c, progress: p } = data;
  if (!c.revision) return null;
  return (
    <section className="panel mod-progress" aria-label="最近变更">
      <div className="mod-row" aria-live="polite">
        <Badge value={c.phase} />
        <strong>
          #{c.revision} · {label(data.definitions, c.module)}
        </strong>
        {c.action === 'DISABLE' && (
          <span>
            待回执 {p.waiting} · 任务 {p.tasks} · 运行 {p.runs} · 待核实 {p.needsAttention}
          </span>
        )}
        <small>
          {c.phase === 'DRAINING' ? '排空截止 ' + formatTime(c.deadline) : formatTime(c.updatedAt)}
        </small>
        <button className="text-button" onClick={() => view(c.revision)}>
          查看原清单
        </button>
      </div>
      {c.problem && (
        <p role="alert">
          {c.problem}
          {c.phase === 'FAILED' && '。修复后请重新预检。'}
        </p>
      )}
      {p.needsAttention > 0 && <p>请对照任务记录和设备实际状态核实结果。系统不会自动重发。</p>}
    </section>
  );
}
function ModuleDetails({
  resetFilters,
  data,
  selected,
  open,
  busy,
}: {
  data: Management;
  selected: Definition;
  resetFilters: () => void;
  open: (id: string, action: Intent) => void;
  busy: boolean;
}) {
  const { definitions, capabilities: plan } = data;
  const { id } = selected;
  const installed = plan.installed.includes(id);
  const on = plan.enabled.includes(id);
  const state = stateOf(data, id);
  const fixed = ['core', 'access'].includes(id);
  const advice = plan.availability[id]?.advice;
  const missing = plan.missingOptional[id] ?? [];
  const reverse = definitions.filter((d) => d.requires?.includes(id)).map((d) => d.id);
  const optional = definitions
    .filter((d) => d.optional?.includes(id) && plan.enabled.includes(d.id))
    .map((d) => d.id);
  const reason = state === 'FAILED' ? data.current.problem : advice;
  function dependencies(title: string, ids: string[] | null) {
    return (
      <div>
        <dt>{title}</dt>
        <dd>
          {ids?.length
            ? ids.map((item) => {
                const state = stateOf(data, item);
                return (
                  <a
                    key={item}
                    className="mod-dependency"
                    onClick={resetFilters}
                    href={'#/modules?id=' + item}
                  >
                    {label(definitions, item)}
                    {state !== 'READY' && <span> · {names[state]}</span>}
                    <ChevronRight size={13} />
                  </a>
                );
              })
            : '无'}
        </dd>
      </div>
    );
  }
  return (
    <section className="panel mod-detail" aria-label="模块详情">
      <div className="mod-detail-title">
        <div className="mod-row">
          <h2>{selected.label}</h2>
          <Badge value={state} />
          <code>{id}</code>
        </div>
        <p>{descriptions[id]}</p>
        {reason && (
          <div className="mod-advice">
            {reason}
            {on && id === 'mqtt' && (
              <>
                {' '}
                ·{' '}
                <a className="mod-link" href="#/nodes?tab=connectors">
                  配置连接
                </a>
              </>
            )}
            {on && id === 'ai' && (
              <>
                {' '}
                ·{' '}
                <a className="mod-link" href="#/settings">
                  系统设置
                </a>
              </>
            )}
          </div>
        )}
        {missing.length > 0 && (
          <p>缺少可选能力 · {missing.map((i) => label(definitions, i)).join('、')}</p>
        )}
        <div className="mod-row">
          <small>
            {!installed
              ? '修改安装清单并重启后可启用'
              : fixed
                ? '系统必需，始终启用'
                : changing(data.current.phase)
                  ? '请等待当前变更完成'
                  : on
                    ? '已安装 · 停用时保留原配置'
                    : '已安装 · 可在线启用'}
          </small>
          {installed && !fixed && (
            <button
              className="button secondary small"
              disabled={busy || changing(data.current.phase)}
              onClick={() => open(id, on ? 'DISABLE' : 'ENABLE')}
            >
              <ScanSearch size={16} />
              {on ? '预检停用' : '预检启用'}
            </button>
          )}
        </div>
      </div>
      <dl className="mod-properties">
        <div>
          <dt>提供能力</dt>
          <dd>
            {selected.provides.map((v) => (
              <code key={v}>{v}</code>
            ))}
          </dd>
        </div>
        {dependencies('必需依赖', selected.requires)}
        {dependencies('可选依赖', selected.optional)}
        {dependencies('依赖此模块', reverse)}
        {dependencies('使用可选能力', optional)}
      </dl>
    </section>
  );
}

function Inventory({
  data,
  id,
  open,
  busy,
}: {
  data: Management;
  id: string;
  open: (id: string, action: Intent) => void;
  busy: boolean;
}) {
  const active = useRef<HTMLAnchorElement>(null);
  useEffect(() => {
    active.current?.scrollIntoView({ block: 'nearest' });
  }, [id]);
  const [query, search] = useState('');
  const [filter, choose] = useState('');
  const { definitions } = data;
  const rows = definitions.filter(
    (def) =>
      [def.id, def.label, ...def.provides].some((v) =>
        v.toLowerCase().includes(query.trim().toLowerCase()),
      ) &&
      (!filter || stateOf(data, def.id) === filter),
  );
  const selected = rows.find((d) => d.id === id) ?? rows[0];
  return (
    <>
      <div className="mod-fields">
        <input
          type="search"
          aria-label="搜索模块"
          placeholder="搜索模块、标识或能力"
          value={query}
          onChange={(e) => search(e.target.value)}
        />
        <select aria-label="运行状态" value={filter} onChange={(e) => choose(e.target.value)}>
          <option value="">全部状态（{definitions.length}）</option>
          {[...new Set(definitions.map((d) => stateOf(data, d.id)).concat(filter || []))].map(
            (s) => (
              <option key={s} value={s}>
                {names[s]}（{definitions.filter((d) => stateOf(data, d.id) === s).length}）
              </option>
            ),
          )}
        </select>
      </div>
      {!selected ? (
        <p className="mini-empty">没有匹配的模块</p>
      ) : (
        <div className="mod-grid">
          <nav className="panel mod-list" aria-label="模块列表">
            {rows.map((d) => (
              <a
                key={d.id}
                href={'#/modules?id=' + d.id}
                aria-current={d === selected ? 'page' : undefined}
                ref={d === selected ? active : undefined}
              >
                <span>
                  {d.label}
                  <small>{d.id}</small>
                </span>
                <Badge value={stateOf(data, d.id)} />
                <ChevronRight size={15} />
              </a>
            ))}
          </nav>
          <ModuleDetails
            resetFilters={() => {
              search('');
              choose('');
            }}
            data={data}
            selected={selected}
            open={open}
            busy={busy}
          />
        </div>
      )}
    </>
  );
}

async function preflight(module: string, action: Intent) {
  return post<Impact>('/modules/preflight', { module, action });
}
export default function ModulesPage({ id }: { id: string }) {
  const [audit, showAudit] = useState(false);
  const [pending, setPending] = useState(false);
  const [busy, setBusy] = useState(false);
  const [failure, setFailure] = useState('');
  const [selection, show] = useState<Selection>();
  const { data, error, reload } = useResource<Management>('/modules/manage', pending ? 850 : 6000);
  const last = useRef('');
  const revision = data?.current.revision;
  const phase = data?.current.phase;
  useEffect(() => {
    if (!phase) return;
    setPending(changing(phase));
    const key = revision + '-' + phase;
    if (last.current && last.current !== key) refreshModules();
    last.current = key;
  }, [revision, phase]);
  async function inspect(load: () => Promise<Impact>, history?: number) {
    if (busy) return;
    setBusy(true);
    setFailure('');
    try {
      show({ impact: await load(), history });
    } catch (e) {
      setFailure(message(e));
      void reload();
    } finally {
      setBusy(false);
    }
  }
  function view(revision: number) {
    void inspect(() => api<Impact>('/modules/changes/' + revision), revision);
  }
  if (error) return <ErrorBanner error={error} retry={reload} />;
  if (!data) return <Loading />;
  const { capabilities: p, definitions } = data;
  return (
    <>
      <PageHeader
        title="模块管理"
        description={
          '已安装 ' +
          p.installed.length +
          ' / ' +
          definitions.length +
          ' · 已启用 ' +
          p.enabled.length +
          ' · 修订 ' +
          revision
        }
        action={
          <>
            <button className="button secondary" onClick={() => showAudit(!audit)}>
              {audit ? (
                <>
                  <Network size={16} />
                  模块列表
                </>
              ) : (
                <>
                  <History size={16} />
                  变更记录
                </>
              )}
            </button>
            <RefreshButton onClick={() => void reload()} />
          </>
        }
      />
      <div className="mod-console">
        <ChangeStatus data={data} view={view} />
        <ErrorBanner error={failure} />
        {audit ? (
          <section className="panel mod-history" aria-label="变更记录">
            <h2>最近 50 次变更</h2>
            {!data.history.length && <p>还没有在线变更记录。</p>}
            {data.history.map((c) => (
              <article key={c.revision}>
                <div className="mod-row">
                  <Badge value={c.phase} />
                  <strong>
                    #{c.revision} · {c.action === 'DISABLE' ? '停用' : '启用'}
                    {label(definitions, c.module)}
                  </strong>
                  <small>
                    {formatTime(c.createdAt)} · 操作人 {c.actorId}
                  </small>
                  <button className="text-button" disabled={busy} onClick={() => view(c.revision)}>
                    影响清单
                  </button>
                </div>
                <p>{c.reason}</p>
                <small>涉及 {c.affected.map((i) => label(definitions, i)).join('、')}</small>
                {c.problem && <p>{c.problem}</p>}
              </article>
            ))}
          </section>
        ) : (
          <Inventory
            id={id}
            data={data}
            busy={busy}
            open={(module, action) => void inspect(() => preflight(module, action))}
          />
        )}
      </div>
      {selection && (
        <ModuleImpact
          data={data}
          selection={selection}
          close={() => show(undefined)}
          again={async () =>
            show({ impact: await preflight(selection.impact.module, selection.impact.action) })
          }
        />
      )}
    </>
  );
}
