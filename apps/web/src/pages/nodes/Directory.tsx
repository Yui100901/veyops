import { useState } from 'react';
import { Cpu, Radio, Search, Server } from 'lucide-react';
import { formatTime, navigate, useResource } from '../../api';
import { Empty, ErrorBanner, Field, Loading } from '../../components';
import { ReportSummary } from './NodeReports';
import { GroupBanner } from './NodeGroups';
import { parseTags, type Catalog, type NodeGroup, type NodeRow, type Page } from './model';

export function nodeHref(params: URLSearchParams, changes: Record<string, string | undefined>) {
  const query = new URLSearchParams(params);
  for (const [key, value] of Object.entries(changes)) {
    if (value) query.set(key, value);
    else query.delete(key);
  }
  return '#/nodes' + (query.size ? '?' + query : '');
}

function FilterBar({
  params,
  catalog,
  groups,
}: {
  params: URLSearchParams;
  catalog: Catalog;
  groups: NodeGroup[];
}) {
  const category = params.get('categoryId') ?? '';
  const type = params.get('typeId') ?? '';
  const [q, setQ] = useState(params.get('q') ?? '');
  const [tags, setTags] = useState(params.getAll('tag').join('，'));
  const types = Array.from(
    new Map(
      catalog.types.filter((t) => !category || t.categoryId === category).map((t) => [t.id, t]),
    ).values(),
  );
  function update(changes: Record<string, string | undefined>) {
    const next = new URLSearchParams(params);
    next.delete('tag');
    for (const t of parseTags(tags)) next.append('tag', t);
    navigate(nodeHref(next, { q: q.trim(), page: undefined, ...changes }).slice(1));
  }
  return (
    <form
      className="node-filters"
      aria-label="筛选节点"
      onSubmit={(e) => {
        e.preventDefault();
        update({});
      }}
    >
      <Field label="关键词">
        <input
          aria-label="关键词"
          type="search"
          value={q}
          onChange={(e) => setQ(e.target.value)}
          placeholder="名称、主机或标识"
          maxLength={160}
        />
      </Field>
      <Field label="分类">
        <select
          aria-label="分类"
          value={category}
          onChange={(e) => {
            const id = e.target.value;
            update({
              categoryId: id,
              typeId: !id || types.find((t) => t.id === type)?.categoryId === id ? type : undefined,
            });
          }}
        >
          <option value="">全部分类</option>
          {catalog.categories.map((c) => (
            <option key={c.id} value={c.id}>
              {c.name}
            </option>
          ))}
        </select>
      </Field>
      <Field label="类型">
        <select aria-label="类型" value={type} onChange={(e) => update({ typeId: e.target.value })}>
          <option value="">全部类型</option>
          {types.map((t) => (
            <option key={t.id} value={t.id}>
              {t.name}
            </option>
          ))}
        </select>
      </Field>
      <Field label="节点组">
        <select
          aria-label="节点组"
          value={params.get('groupId') ?? ''}
          onChange={(e) => update({ groupId: e.target.value })}
        >
          <option value="">全部分组</option>
          <option value="ungrouped">未分组</option>
          {groups.map((g) => (
            <option key={g.id} value={g.id}>
              {g.name}
            </option>
          ))}
        </select>
      </Field>
      <Field label="管理状态">
        <select
          aria-label="管理状态"
          value={params.get('state') ?? ''}
          onChange={(e) => update({ state: e.target.value })}
        >
          <option value="">全部状态</option>
          <option value="ACTIVE">启用中</option>
          <option value="PAUSED">已暂停</option>
        </select>
      </Field>
      <Field label="标签">
        <input
          aria-label="标签"
          type="search"
          maxLength={320}
          value={tags}
          placeholder="用逗号分隔"
          onChange={(e) => setTags(e.target.value)}
        />
      </Field>
      <div className="node-actions">
        <button className="button primary">
          <Search size={16} />
          筛选
        </button>
        <button
          className="text-button"
          type="button"
          onClick={() => {
            setTags('');
            setQ('');
            navigate('/nodes');
          }}
        >
          清空筛选
        </button>
      </div>
    </form>
  );
}

function DirectoryRow({ node: n, params }: { node: NodeRow; params: URLSearchParams }) {
  const Icon = n.typeId === 'server' ? Server : n.categoryId === 'iot' ? Radio : Cpu;
  return (
    <div className="node-dir-row">
      <div className="node-info">
        <span className="node-symbol">
          <Icon size={17} />
        </span>
        <a className="node-name" aria-label={n.name} href={nodeHref(params, { nodeId: n.id })}>
          <strong>{n.name}</strong>
          <small>
            {n.host ?? n.id.slice(0, 8)}
            {n.tags.length ? ' · ' + n.tags.join('、') : ''}
          </small>
        </a>
      </div>
      <span>
        {n.typeName}
        <small>
          {n.categoryName} · v{n.typeVersion}
        </small>
      </span>
      <div className="node-actions">
        {n.groups.length ? (
          n.groups.map((g) => (
            <a
              key={g.id}
              className="node-badge"
              href={nodeHref(params, { groupId: g.id, page: undefined })}
            >
              {g.name}
            </a>
          ))
        ) : (
          <span className="node-dim">未分组</span>
        )}
      </div>
      <span className={'node-badge ' + n.state}>{n.state === 'ACTIVE' ? '启用中' : '已暂停'}</span>
      <div className="node-last">
        <span>{n.lastContactAt ? formatTime(n.lastContactAt) : '暂无通信'}</span>
        <small>
          {n.typeId === 'server' ? (
            ({ ONLINE: '连接正常', OFFLINE: '连接失败', UNKNOWN: '待检测' }[
              n.connectionStatus ?? 'UNKNOWN'
            ] ?? '待检测')
          ) : (
            <ReportSummary summary={n.summary} />
          )}
        </small>
      </div>
      <a
        className="text-link"
        aria-label={'查看 ' + n.name}
        href={nodeHref(params, { nodeId: n.id })}
      >
        详情
      </a>
    </div>
  );
}
export function Directory({
  params,
  catalog,
  groups,
  edit,
}: {
  params: URLSearchParams;
  catalog: Catalog;
  groups: NodeGroup[];
  edit?: (g: NodeGroup) => void;
}) {
  const query = new URLSearchParams();
  for (const key of ['q', 'categoryId', 'typeId', 'tag', 'state', 'groupId', 'page', 'pageSize'])
    for (const value of params.getAll(key)) if (value) query.append(key, value);
  const { data, loading, error, reload } = useResource<Page>('/nodes?' + query, 30000);
  const group = groups.find((g) => g.id === params.get('groupId'));
  const missing = !!params.get('groupId') && params.get('groupId') !== 'ungrouped' && !group;
  const size = data?.pageSize ?? 30;
  const page = data?.page ?? 1;
  const pages = Math.max(1, Math.ceil((data?.total ?? 0) / size));
  function go(next: number) {
    navigate(nodeHref(params, { page: String(next) }).slice(1));
  }
  return (
    <section className="panel node-directory">
      <FilterBar key={query.toString()} params={params} catalog={catalog} groups={groups} />
      {missing && (
        <p className="node-note" role="alert">
          原分组已失效，请选择其他节点组。
        </p>
      )}
      <ErrorBanner error={error} retry={reload} />
      {loading ? (
        <Loading />
      ) : (
        !error &&
        data && (
          <>
            {group && (
              <GroupBanner
                group={group}
                edit={edit}
                shown={data.items.length}
                matches={data.total}
              />
            )}
            <div className="node-directory-body">
              <div className="node-dir-row node-dir-head" aria-hidden="true">
                <span>节点 · {data.total}</span>
                <span>类型 / 分类</span>
                <span>所属节点组</span>
                <span>管理状态</span>
                <span>最新通信 / 摘要</span>
                <span>操作</span>
              </div>
              {!data.items.length ? (
                <Empty
                  icon={<Cpu />}
                  title={
                    page > pages
                      ? '本页已无数据'
                      : group?.memberCount === 0
                        ? '此组暂无成员'
                        : query.size
                          ? '没有匹配的节点'
                          : '尚无节点'
                  }
                  description={
                    page > pages
                      ? '返回有效页继续查看。'
                      : group?.memberCount === 0
                        ? '可以在编辑节点组中添加成员。'
                        : query.size
                          ? '请调整或清空筛选条件。'
                          : '管理员可接入服务器、设备或其他对象。'
                  }
                  action={
                    page > pages && (
                      <button className="text-button" onClick={() => go(1)}>
                        返回首页
                      </button>
                    )
                  }
                />
              ) : (
                data.items.map((n) => <DirectoryRow key={n.id} node={n} params={params} />)
              )}
            </div>
            <div className="node-page">
              <span>共 {data.total} 个节点</span>
              <div className="node-actions">
                <select
                  aria-label="每页数量"
                  value={size}
                  onChange={(e) =>
                    navigate(
                      nodeHref(params, { page: undefined, pageSize: e.target.value }).slice(1),
                    )
                  }
                >
                  {[...new Set([10, 30, 50, 100, size])].map((n) => (
                    <option key={n} value={n}>
                      {n} 个 / 页
                    </option>
                  ))}
                </select>
                <button
                  className="button secondary small"
                  disabled={page <= 1}
                  onClick={() => go(page - 1)}
                >
                  上一页
                </button>
                <span>
                  {page} / {pages}
                </span>
                <button
                  className="button secondary small"
                  disabled={page >= pages}
                  onClick={() => go(page + 1)}
                >
                  下一页
                </button>
              </div>
            </div>
          </>
        )
      )}
    </section>
  );
}
