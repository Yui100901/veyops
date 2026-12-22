import { useContext, useEffect, useId, useRef, useState, type KeyboardEvent } from 'react';
import {
  Activity,
  Box,
  Boxes,
  Braces,
  Container,
  FolderGit2,
  GitFork,
  Layers3,
  Network,
  Cpu,
  Router,
  Package,
  Search,
  Server,
} from 'lucide-react';
import { ModuleContext } from './modules';
import { api, message } from './api';
import { ErrorBanner } from './components';
import { deliveryPath } from './pages/delivery/delivery-route';
import { serverResourceHref } from './pages/infrastructure/server-resource-route';
import {
  projectEntryPath,
  projectGraphPath,
  projectResourcePath,
} from './pages/projects/project-workspace-route';
import './global-resource-search.css';

const types = {
  MONITOR: { label: '服务监控', icon: Activity },
  GATEWAY: { label: 'HTTPS 网关', icon: Router },
  CONTAINER: { label: '容器实例', icon: Container },
  SERVER: { label: '服务器', icon: Server },
  NODE: { label: '节点', icon: Cpu },
  NODE_GROUP: { label: '节点组', icon: Network },
  SERVER_GROUP: { label: '纯服务器组', icon: Network },
  DOCKER_IMAGE: { label: 'Docker 镜像', icon: Container },
  PROJECT: { label: '项目', icon: FolderGit2 },
  SERVICE: { label: '服务', icon: Box },
  ARTIFACT_DEFINITION: { label: '产物定义', icon: Package },
  ARTIFACT_VERSION: { label: '产物版本', icon: Boxes },
  REPOSITORY: { label: '仓库', icon: GitFork },
  ENVIRONMENT_SET: { label: '变量集合', icon: Braces },
  OPERATION_PLAN: { label: '运维方案', icon: Layers3 },
} as const;
type Kind = keyof typeof types;
type WorkspaceKind =
  'MONITOR' | 'SERVER' | 'SERVER_GROUP' | 'NODE' | 'NODE_GROUP' | 'PROJECT' | 'OPERATION_PLAN';
type Hit = { id: string; name: string; identifier: string; projectName?: string } & (
  | { kind: WorkspaceKind }
  | { kind: 'GATEWAY' | 'CONTAINER'; href: string }
  | { kind: 'DOCKER_IMAGE'; serverId: string; imageId: string }
  | { kind: 'DOCKER_IMAGE'; registryId: string; repository: string; tag?: string; after?: string }
  | {
      kind: Exclude<Kind, WorkspaceKind | 'DOCKER_IMAGE' | 'GATEWAY' | 'CONTAINER'>;
      projectId: string;
    }
);
type SearchPage = { items: Hit[]; hasMore: boolean };

function resourceHref(hit: Hit, flows: boolean) {
  switch (hit.kind) {
    case 'GATEWAY':
    case 'CONTAINER':
      return hit.href;
    case 'MONITOR':
      return '#/service-management/' + encodeURIComponent(hit.id);
    case 'NODE':
      return '#/nodes?' + new URLSearchParams({ nodeId: hit.id });
    case 'NODE_GROUP':
      return '#/nodes?' + new URLSearchParams({ groupId: hit.id });
    case 'SERVER':
      return serverResourceHref({ serverId: hit.id });
    case 'SERVER_GROUP':
      return serverResourceHref({ groupId: hit.id });
    case 'DOCKER_IMAGE': {
      if ('serverId' in hit)
        return '#/images?' + new URLSearchParams({ serverId: hit.serverId, imageId: hit.imageId });
      const params = new URLSearchParams({
        registryId: hit.registryId,
        repository: hit.repository,
      });
      if (hit.tag) params.set('tag', hit.tag);
      if (hit.tag && hit.after) params.set('after', hit.after);
      return '#/images?' + params;
    }
    case 'OPERATION_PLAN':
      return '#/operations/plans?' + new URLSearchParams({ planId: hit.id });
    case 'PROJECT':
      return '#' + (flows ? projectGraphPath(hit.id) : projectEntryPath(hit.id, 'overview', {}));
    case 'REPOSITORY':
      return (
        '#' + projectResourcePath(hit.projectId, { resource: 'repositories', repositoryId: hit.id })
      );
    case 'SERVICE':
      return '#' + projectResourcePath(hit.projectId, { resource: 'services', serviceId: hit.id });
    case 'ENVIRONMENT_SET':
      return (
        '#' +
        projectResourcePath(hit.projectId, {
          resource: 'environment-sets',
          environmentSetId: hit.id,
        })
      );
    case 'ARTIFACT_DEFINITION':
      return '#' + deliveryPath(hit.projectId, 'artifacts', { artifactDefinitionId: hit.id });
    case 'ARTIFACT_VERSION':
      return '#' + deliveryPath(hit.projectId, 'artifacts', { recordId: hit.id });
  }
}

function SearchPanel({ close, id, admin }: { close: () => void; id: string; admin: boolean }) {
  const plan = useContext(ModuleContext);
  const flows = !plan || plan.enabled.includes('flows');
  const [text, setText] = useState('');
  const [kind, setKind] = useState('');
  const [active, setActive] = useState(0);
  const [retry, setRetry] = useState(0);
  const [response, setResponse] = useState<{ key: string; data?: SearchPage; error?: string }>();
  const list = useRef<HTMLUListElement>(null);
  const input = useRef<HTMLInputElement>(null);
  const q = text.trim();
  const search = q ? '/resources/search?' + new URLSearchParams(kind ? { q, kind } : { q }) : '';
  const key = search + ':' + retry;
  const current = response?.key === key ? response : undefined;
  const hits = current?.data?.items ?? [];
  const listId = id + '-results';
  useEffect(() => {
    input.current?.focus();
  }, []);
  useEffect(() => {
    if (!search) return;
    const controller = new AbortController();
    const timer = window.setTimeout(async () => {
      try {
        const data = await api<SearchPage>(search, { signal: controller.signal });
        if (!controller.signal.aborted) setResponse({ key, data });
      } catch (err) {
        if (!controller.signal.aborted) setResponse({ key, error: message(err) });
      }
    }, 180);
    return () => {
      clearTimeout(timer);
      controller.abort();
    };
  }, [search, key]);

  function onInputKey(event: KeyboardEvent<HTMLInputElement>) {
    if (event.nativeEvent.isComposing || !hits.length) return;
    if (event.key === 'Enter' && hits[active]) {
      event.preventDefault();
      window.location.hash = resourceHref(hits[active], flows);
      close();
    } else if (event.key === 'ArrowDown' || event.key === 'ArrowUp') {
      event.preventDefault();
      const direction = event.key === 'ArrowDown' ? 1 : -1;
      const next = (active + direction + hits.length) % hits.length;
      setActive(next);
      list.current?.children[next]?.scrollIntoView({ block: 'nearest' });
    }
  }
  return (
    <section id={id} role="search" aria-label="搜索工作台资源" className="resource-search-panel">
      <div className="resource-search-controls">
        <label className="resource-search-keyword">
          <Search size={17} aria-hidden="true" />
          <input
            ref={input}
            type="search"
            role="combobox"
            aria-label="搜索关键词"
            aria-haspopup="listbox"
            aria-autocomplete="list"
            aria-expanded={hits.length > 0}
            aria-controls={listId}
            aria-activedescendant={hits[active] ? listId + '-' + active : undefined}
            placeholder={
              kind === 'DOCKER_IMAGE' ? '搜索镜像名、标签、ID 或摘要' : '搜索名称、标识或地址'
            }
            maxLength={160}
            value={text}
            onChange={(e) => {
              setText(e.target.value);
              setActive(0);
            }}
            onKeyDown={onInputKey}
          />
        </label>
        <select
          aria-label="资源类型"
          value={kind}
          onChange={(e) => {
            setKind(e.target.value);
            setActive(0);
            input.current?.focus();
          }}
        >
          <option value="">全部资源</option>
          {Object.entries(types)
            .filter(
              ([k]) =>
                (!plan?.resourceKinds || plan.resourceKinds.includes(k)) &&
                (admin || k !== 'GATEWAY'),
            )
            .map(([value, { label }]) => (
              <option key={value} value={value}>
                {label}
              </option>
            ))}
        </select>
      </div>
      <div className="resource-search-status" role="status">
        {!q
          ? '输入关键词查找资源'
          : current?.error
            ? null
            : !current
              ? '正在搜索…'
              : !hits.length
                ? '未找到匹配资源'
                : current.data?.hasMore
                  ? `显示前 ${hits.length} 项结果，可缩小范围`
                  : `${hits.length} 项结果`}
      </div>
      {current?.error && <ErrorBanner error={current.error} retry={() => setRetry((n) => n + 1)} />}
      <ul
        id={listId}
        ref={list}
        role="listbox"
        aria-label="搜索结果"
        className="resource-search-results"
        hidden={!hits.length}
      >
        {hits.map((hit, index) => {
          const { label, icon: Icon } = types[hit.kind];
          const detail = [hit.identifier !== hit.name && hit.identifier, hit.projectName]
            .filter(Boolean)
            .join(' · ');
          return (
            <li key={hit.kind + hit.id} role="presentation">
              <a
                href={resourceHref(hit, flows)}
                id={listId + '-' + index}
                role="option"
                aria-selected={index === active}
                tabIndex={-1}
                onClick={close}
                onMouseEnter={() => setActive(index)}
              >
                <Icon size={17} aria-hidden="true" />
                <span className="resource-search-text">
                  <strong>{hit.name}</strong>
                  {detail && <small>{detail}</small>}
                </span>
                <span className="resource-search-kind">{label}</span>
              </a>
            </li>
          );
        })}
      </ul>
    </section>
  );
}

export function GlobalResourceSearch({ admin }: { admin: boolean }) {
  const [open, setOpen] = useState(false);
  const root = useRef<HTMLDivElement>(null);
  const trigger = useRef<HTMLButtonElement>(null);
  const id = useId();
  useEffect(() => {
    function shortcut(e: globalThis.KeyboardEvent) {
      if (
        !(e.ctrlKey || e.metaKey) ||
        e.altKey ||
        e.shiftKey ||
        e.key.toLowerCase() !== 'k' ||
        e.isComposing ||
        document.querySelector('dialog[open]')
      )
        return;
      e.preventDefault();
      setOpen(true);
      root.current?.querySelector('input')?.focus();
    }
    document.addEventListener('keydown', shortcut);
    return () => document.removeEventListener('keydown', shortcut);
  }, []);
  useEffect(() => {
    if (!open) return;
    function outside(event: PointerEvent) {
      if (event.target instanceof Node && !root.current?.contains(event.target)) setOpen(false);
    }
    document.addEventListener('pointerdown', outside);
    return () => document.removeEventListener('pointerdown', outside);
  }, [open]);
  function dismiss() {
    setOpen(false);
    trigger.current?.focus();
  }
  return (
    <div
      className="resource-search"
      ref={root}
      onBlur={(e) => {
        if (e.relatedTarget instanceof Node && !e.currentTarget.contains(e.relatedTarget))
          setOpen(false);
      }}
      onKeyDown={(e) => {
        if (open && e.key === 'Escape' && !e.nativeEvent.isComposing) {
          e.preventDefault();
          e.stopPropagation();
          dismiss();
        }
      }}
    >
      <button
        ref={trigger}
        type="button"
        className="resource-search-trigger"
        aria-label="全局资源搜索"
        title="全局资源搜索（Ctrl / ⌘ + K）"
        aria-expanded={open}
        aria-controls={open ? id : undefined}
        onClick={() => setOpen((v) => !v)}
      >
        <Search size={17} aria-hidden="true" />
        <span>搜索资源</span>
        <kbd>{/Mac|iPhone|iPad/.test(navigator.platform) ? '⌘ K' : 'Ctrl K'}</kbd>
      </button>
      {open && <SearchPanel admin={admin} id={id} close={dismiss} />}
    </div>
  );
}
