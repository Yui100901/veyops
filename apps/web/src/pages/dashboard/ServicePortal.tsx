import { useEffect, useId, useState, type FormEvent } from 'react';
import { ArrowUpRight, Check, ChevronDown, Copy, Search, Star } from 'lucide-react';
import { api, message, refreshResourceLists, useResource } from '../../api';
import { ErrorBanner, Modal, Section } from '../../components';
import {
  ProjectAccessLinks,
  copyProjectAccessUrl,
  projectAccessUrl,
  type ProjectAccessLink,
} from '../projects/ProjectAccessLinks';
import { AddressProbeBadge } from '../projects/AddressProbe';
import type { AddressProbeSummary } from '../projects/address-probe-data';
import './service-portal.css';

import type { components } from '../../generated/wave1';

type PortalAddress = ProjectAccessLink & { probe?: AddressProbeSummary | null };
type PortalService = Omit<components['schemas']['ServiceEntry'], 'addresses'> & {
  addresses: PortalAddress[];
};
type Page<T> = { items: T[]; page: number; pageSize: number; total: number };
type Choice = components['schemas']['Choice'];
type FilterKind = 'projects' | 'tags';

function Pager({
  data,
  change,
  label,
}: {
  data: Page<unknown>;
  change: (page: number) => void;
  label: string;
}) {
  const count = Math.ceil(data.total / data.pageSize);
  if (count < 2) return null;
  return (
    <nav aria-label={label} className="service-portal-pager">
      <span>
        第 {data.page} / {count} 页
      </span>
      <button
        type="button"
        className="button secondary small"
        disabled={data.page <= 1}
        onClick={() => change(data.page - 1)}
      >
        上一页
      </button>
      <button
        type="button"
        className="button secondary small"
        disabled={data.page >= count}
        onClick={() => change(data.page + 1)}
      >
        下一页
      </button>
    </nav>
  );
}

function FilterDialog({
  kind,
  selected,
  onSelect,
  onClose,
}: {
  kind: FilterKind;
  selected?: Choice;
  onSelect: (choice?: Choice) => void;
  onClose: () => void;
}) {
  const name = kind === 'projects' ? '项目' : '标签';
  const [text, setText] = useState('');
  const [q, setQ] = useState('');
  const [page, setPage] = useState(1);
  const params = new URLSearchParams({ kind, q, page: String(page) });
  const options = useResource<Page<Choice>>('/service-portal/options?' + params);
  useEffect(() => {
    const timer = window.setTimeout(() => {
      setQ(text.trim());
      setPage(1);
    }, 200);
    return () => window.clearTimeout(timer);
  }, [text]);
  return (
    <Modal title={'选择' + name} onClose={onClose}>
      <div className="form-body service-portal-options">
        <input
          type="search"
          aria-label={'搜索' + name}
          maxLength={160}
          placeholder={'搜索' + name}
          value={text}
          onChange={(event) => setText(event.target.value)}
        />
        <button type="button" className="service-portal-option" onClick={() => onSelect()}>
          全部{name}
          {!selected && <Check size={15} aria-hidden="true" />}
        </button>
        <ErrorBanner error={options.error} retry={options.reload} />
        <div className="service-portal-options-list">
          {options.loading && (
            <p className="muted" role="status">
              正在加载…
            </p>
          )}
          {options.data?.items.map((choice) => (
            <button
              key={choice.id}
              type="button"
              className="service-portal-option"
              onClick={() => onSelect(choice)}
            >
              {choice.name}
              {choice.id === selected?.id && <Check size={15} aria-hidden="true" />}
            </button>
          ))}
          {options.data?.total === 0 && <p className="muted">没有匹配的{name}</p>}
        </div>
        {options.data && <Pager data={options.data} change={setPage} label={name + '选项分页'} />}
      </div>
    </Modal>
  );
}

function ServiceCard({
  service,
  busy,
  toggle,
}: {
  service: PortalService;
  busy: boolean;
  toggle: (service: PortalService) => void;
}) {
  const [feedback, setFeedback] = useState('');
  const [showAddress, setShowAddress] = useState(false);
  const title = useId();
  const primary = service.addresses[0];
  const href = primary && projectAccessUrl(primary.url);
  const favoriteLabel = service.favorite ? '取消收藏' : '收藏';
  async function copyPrimary() {
    if (!href) return;
    const copied = await copyProjectAccessUrl(primary.url);
    if (!copied) setShowAddress(true);
    setFeedback(copied ? '已复制主入口地址' : '复制失败，请手动复制地址。');
  }
  return (
    <article aria-labelledby={title} className="service-portal-card">
      <div className="service-portal-card-heading">
        <div>
          <small className="muted">{service.projectName}</small>
          <h3 id={title}>
            {href ? (
              <a href={href} target="_blank" rel="noopener noreferrer">
                {service.name}
                <ArrowUpRight size={16} aria-hidden="true" />
              </a>
            ) : (
              service.name
            )}
          </h3>
        </div>
        <button
          type="button"
          className="icon-button bare service-portal-star"
          aria-pressed={service.favorite}
          aria-label={favoriteLabel + '「' + service.name + '」'}
          title={favoriteLabel}
          disabled={busy}
          onClick={() => toggle(service)}
        >
          <Star size={17} fill={service.favorite ? 'currentColor' : 'none'} aria-hidden="true" />
        </button>
      </div>
      {href ? (
        <div className="service-portal-entry">
          <button
            type="button"
            className="service-portal-primary-name"
            title={primary.url}
            aria-label={`显示「${primary.name}」的完整地址`}
            aria-expanded={showAddress}
            onClick={() => setShowAddress((shown) => !shown)}
          >
            主入口 · {primary.name}
          </button>
          <AddressProbeBadge addressId={primary.id} name={primary.name} probe={primary.probe} />
          <button
            type="button"
            className="icon-button bare"
            aria-label={'复制「' + primary.name + '」的地址'}
            title="复制主入口地址"
            onClick={() => void copyPrimary()}
          >
            <Copy size={14} aria-hidden="true" />
          </button>
        </div>
      ) : (
        <small className="muted">暂无可用主入口</small>
      )}
      {showAddress && href && <code className="service-portal-url">{primary.url}</code>}
      {feedback && (
        <small className="muted" role="status">
          {feedback}
        </small>
      )}
      {service.addresses.length > 1 && (
        <details className="service-portal-more">
          <summary>其他入口（{service.addresses.length - 1}）</summary>
          <ProjectAccessLinks
            density="compact"
            addresses={service.addresses.slice(1)}
            title=""
            showEmpty
          />
        </details>
      )}
    </article>
  );
}

function ServiceList({
  filters,
  page,
  onPage,
  busy,
  toggle,
  favorites = false,
}: {
  filters: URLSearchParams;
  page: number;
  onPage: (page: number) => void;
  busy: string[];
  toggle: (service: PortalService) => void;
  favorites?: boolean;
}) {
  const params = new URLSearchParams(filters);
  params.set('page', String(page));
  params.set('pageSize', favorites ? '6' : '12');
  if (favorites) params.set('favorites', 'true');
  const list = useResource<Page<PortalService>>('/service-portal?' + params, 30000);
  const name = favorites ? '常用服务' : '可访问服务';
  return (
    <>
      <ErrorBanner error={list.error} retry={list.reload} />
      {list.loading && (
        <p className="muted" role="status">
          正在加载服务…
        </p>
      )}
      {list.data && (
        <>
          {list.data.total ? (
            <div className="service-portal-grid">
              {list.data.items.map((item) => (
                <ServiceCard
                  key={item.id}
                  service={item}
                  toggle={toggle}
                  busy={busy.includes(item.id)}
                />
              ))}
            </div>
          ) : (
            <p className="muted service-portal-empty">
              {favorites ? '还没有常用服务，可在服务卡片上点击星标收藏。' : '没有符合条件的服务。'}
            </p>
          )}
          <Pager data={list.data} label={name + '分页'} change={onPage} />
        </>
      )}
    </>
  );
}

export function ServicePortal() {
  const [term, setTerm] = useState('');
  const [query, setQuery] = useState('');
  const [project, setProject] = useState<Choice>();
  const [tag, setTag] = useState<Choice>();
  const [picker, setPicker] = useState<FilterKind>();
  const [page, setPage] = useState(1);
  const [favoritePage, setFavoritePage] = useState(1);
  const [busy, setBusy] = useState<string[]>([]);
  const [error, setError] = useState('');
  const params = new URLSearchParams();
  if (query) params.set('q', query);
  if (project) params.set('projectId', project.id);
  if (tag) params.set('tag', tag.id);
  const search = (event: FormEvent) => {
    event.preventDefault();
    setQuery(term.trim());
    setPage(1);
  };
  async function toggle(item: PortalService) {
    if (busy.includes(item.id)) return;
    setError('');
    setBusy((previous) => [...previous, item.id]);
    try {
      await api('/service-portal/favorites/' + encodeURIComponent(item.id), {
        method: item.favorite ? 'DELETE' : 'PUT',
      });
      refreshResourceLists('/service-portal');
    } catch (err) {
      setError(message(err));
    } finally {
      setBusy((previous) => previous.filter((id) => id !== item.id));
    }
  }
  return (
    <div className="service-portal">
      <ErrorBanner error={error} />
      <Section title="常用服务" body="compact">
        <ServiceList
          key={favoritePage}
          favorites
          filters={new URLSearchParams()}
          page={favoritePage}
          onPage={setFavoritePage}
          busy={busy}
          toggle={toggle}
        />
      </Section>
      <Section title="可访问服务" body="compact">
        <form
          className="service-portal-filters"
          role="search"
          aria-label="搜索服务"
          onSubmit={search}
        >
          <input
            type="search"
            aria-label="服务搜索"
            maxLength={160}
            placeholder="搜索服务、项目或地址名称"
            value={term}
            onChange={(e) => setTerm(e.target.value)}
          />
          <button className="button secondary small">
            <Search size={15} aria-hidden="true" />
            搜索
          </button>
          {(
            [
              ['projects', '项目', project],
              ['tags', '标签', tag],
            ] as const
          ).map(([kind, name, selected]) => (
            <button
              type="button"
              key={kind}
              className="button secondary small"
              aria-haspopup="dialog"
              aria-label={'筛选' + name + '：' + (selected?.name ?? '全部')}
              onClick={() => setPicker(kind)}
            >
              {selected?.name ?? '全部' + name}
              <ChevronDown size={14} aria-hidden="true" />
            </button>
          ))}
          {(query || project || tag || term) && (
            <button
              className="text-button"
              type="button"
              onClick={() => {
                setTerm('');
                setQuery('');
                setProject(undefined);
                setTag(undefined);
                setPage(1);
              }}
            >
              清除筛选
            </button>
          )}
        </form>
        <ServiceList
          key={page + '?' + params.toString()}
          filters={params}
          page={page}
          onPage={setPage}
          busy={busy}
          toggle={toggle}
        />
      </Section>
      {picker && (
        <FilterDialog
          kind={picker}
          selected={picker === 'projects' ? project : tag}
          onClose={() => setPicker(undefined)}
          onSelect={(choice) => {
            if (picker === 'projects') setProject(choice);
            else setTag(choice);
            setPage(1);
            setPicker(undefined);
          }}
        />
      )}
    </div>
  );
}
