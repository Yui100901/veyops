import { useEffect, useState } from 'react';
import { api, message, post } from './api';

const names = {
  NODE: '节点',
  NODE_GROUP: '节点组',
  GATEWAY: 'HTTPS 网关',
  SERVICE: '服务',
  REPOSITORY: '仓库',
  ARTIFACT_DEFINITION: '产物定义',
  ARTIFACT_VERSION: '产物版本',
  CONTAINER: '容器实例',
};
type Kind = keyof typeof names;
export type ResourceRef = { module: string; kind: Kind; id: string; version?: number };
const status = {
  UNAVAILABLE: '资源不可访问',
  ARCHIVED: '已归档',
  MODULE_DISABLED: '模块未启用',
  VERSION_MISMATCH: '引用版本已变更',
};
export type ResourceItem = {
  ref: ResourceRef;
  name?: string;
  status: keyof typeof status | 'AVAILABLE';
  revision?: number;
  state?: string;
  href?: string;
  capabilities?: {
    key: string;
    version: number;
    direction: string;
    ready: boolean;
    canControl: boolean;
  }[];
  related?: ResourceRef[];
};

export function ResourceLink({ item }: { item: ResourceItem }) {
  const label = names[item.ref.kind] + (item.name ? ' · ' + item.name : '');
  return item.status === 'AVAILABLE' && item.href ? (
    <a className="text-link" href={item.href}>
      {label}
    </a>
  ) : (
    <span className="node-dim">
      {label} · {item.status === 'AVAILABLE' ? '无详情' : status[item.status]}
    </span>
  );
}
export function resolveResources(refs: ResourceRef[], signal?: AbortSignal) {
  return post<{ items: ResourceItem[] }>('/resources/resolve', { refs }, signal).then(
    (r) => r.items,
  );
}

export function ResourcePicker({
  onPick,
  kinds = Object.keys(names) as Kind[],
  base = '/resources',
}: {
  onPick: (item: ResourceItem) => void;
  kinds?: Kind[];
  base?: string;
}) {
  const [kind, setKind] = useState<Kind>(kinds[0]);
  const [term, setTerm] = useState('');
  const key = term.trim() ? base + '/search?' + new URLSearchParams({ kind, q: term.trim() }) : '';
  const [result, setResult] = useState<{
    key: string;
    items?: ResourceItem[];
    more?: boolean;
    error?: string;
  }>();
  useEffect(() => {
    if (!key) return;
    const ctrl = new AbortController();
    const { signal } = ctrl;
    const timer = setTimeout(async () => {
      try {
        const hits = await api<{ items: { ref: ResourceRef }[]; hasMore: boolean }>(key, {
          signal,
        });
        const refs = hits.items.map((h) => h.ref).filter(Boolean);
        const rows = refs.length
          ? (await post<{ items: ResourceItem[] }>(base + '/resolve', { refs }, signal)).items
          : [];
        if (!signal.aborted) setResult({ key, items: rows, more: hits.hasMore });
      } catch (e) {
        if (!signal.aborted) setResult({ key, error: message(e) });
      }
    }, 180);
    return () => {
      clearTimeout(timer);
      ctrl.abort();
    };
  }, [key, base]);
  const current = result?.key === key ? result : undefined;
  return (
    <div className="node-stack">
      <div className="node-line">
        <label>
          引用类型
          <select value={kind} onChange={(e) => setKind(e.target.value as Kind)}>
            {kinds.map((k) => (
              <option key={k} value={k}>
                {names[k]}
              </option>
            ))}
          </select>
        </label>
        <label>
          查找资源
          <input
            value={term}
            maxLength={160}
            placeholder="名称、标识或地址"
            onChange={(e) => setTerm(e.target.value)}
          />
        </label>
      </div>
      {key && (
        <div role="status" className="node-dim">
          {current?.error ||
            (!current
              ? '正在查找…'
              : !current.items?.length
                ? '无匹配的资源'
                : current.more
                  ? '已显示前 30 项，可缩小范围'
                  : '')}
        </div>
      )}
      {current?.items?.map((item) => (
        <div className="node-line" key={item.ref.id}>
          <ResourceLink item={item} />
          <small>{item.ref.id}</small>
          <button
            type="button"
            className="button small secondary"
            disabled={item.status !== 'AVAILABLE'}
            onClick={() => onPick(item)}
          >
            选择
          </button>
        </div>
      ))}
    </div>
  );
}
function Relations({ target }: { target: ResourceRef }) {
  const { module, kind, id } = target;
  const [page, setPage] = useState(0);
  const [result, setResult] = useState<{
    items?: ResourceItem[];
    error?: string;
    count?: number;
  }>();
  useEffect(() => {
    const ctrl = new AbortController();
    const { signal } = ctrl;
    async function load() {
      const [item] = await resolveResources([{ module, kind, id }], signal);
      if (item.status !== 'AVAILABLE') return { error: status[item.status] };
      const related = item.related ?? [];
      const refs = related.slice(page * 50, (page + 1) * 50);
      return {
        items: refs.length ? await resolveResources(refs, signal) : [],
        count: related.length,
      };
    }
    void load().then(
      (v) => {
        if (!signal.aborted) setResult(v);
      },
      (e) => {
        if (!signal.aborted) setResult({ error: message(e) });
      },
    );
    return () => ctrl.abort();
  }, [module, kind, id, page]);
  const move = (n: number) => {
    setResult(undefined);
    setPage(n);
  };
  return (
    <div className="node-stack">
      {result?.error || (!result ? '正在读取…' : !result.items?.length ? '暂无关联资源' : null)}
      {result?.items?.map((item) => (
        <div key={item.ref.kind + item.ref.id}>
          <ResourceLink item={item} />
        </div>
      ))}
      {(result?.count ?? 0) > 50 && (
        <div className="node-line">
          <button
            className="text-button"
            type="button"
            disabled={!page}
            onClick={() => move(page - 1)}
          >
            上一页
          </button>
          <span>第 {page + 1} 页</span>
          <button
            className="text-button"
            type="button"
            disabled={(page + 1) * 50 >= (result?.count ?? 0)}
            onClick={() => move(page + 1)}
          >
            下一页
          </button>
        </div>
      )}
    </div>
  );
}
export function RelatedResources({ target }: { target: ResourceRef }) {
  const [open, setOpen] = useState(false);
  return (
    <details className="node-note" onToggle={(e) => setOpen(e.currentTarget.open)}>
      <summary>关联资源</summary>
      {open && <Relations key={target.kind + target.id} target={target} />}
    </details>
  );
}
