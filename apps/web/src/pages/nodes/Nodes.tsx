import { Boxes, Cpu, Plus, Server } from 'lucide-react';
import type { User } from '../../models';
import { navigate, useResource } from '../../api';
import { Empty, ErrorBanner, Loading, PageHeader, RefreshButton, Section } from '../../components';
import { NodeCatalog } from './Catalog';
import { NewNode } from './NodeForm';
import { NodeInspector } from './NodeInspector';
import { useCatalog, type Page } from './model';
import './nodes.css';

export function NodesPage({ user, search }: { user: User; search?: string }) {
  const admin = user.role === 'ADMIN';
  const params = new URLSearchParams(search);
  const catalog = useCatalog();
  const id = params.get('nodeId');
  const newNode = admin && params.get('new') === 'node';
  const definitions = params.get('tab') === 'catalog' && !id && !newNode;
  const page = Number(params.get('page')) || 1;
  const resource = useResource<Page>(
    !definitions && !id && !newNode ? '/nodes?page=' + page : null,
  );
  const data = resource.data;
  const reload = () => {
    void catalog.reload();
    void resource.reload();
  };
  const close = () => navigate('/nodes' + (page > 1 ? '?page=' + page : ''));
  return (
    <div className="nodes">
      <PageHeader
        title="节点管理"
        description="管理服务器、物联设备和其他可控制或上报数据的对象。"
        action={
          !id &&
          !newNode && (
            <div className="node-actions">
              <RefreshButton onClick={reload} />
              {admin && (
                <button className="button primary" onClick={() => navigate('/nodes?new=node')}>
                  <Plus size={17} />
                  接入节点
                </button>
              )}
            </div>
          )
        }
      />
      <nav className="node-nav" aria-label="节点管理">
        <a href="#/nodes" aria-current={!definitions ? 'page' : undefined}>
          <Cpu size={16} />
          节点列表
        </a>
        <a href="#/nodes?tab=catalog" aria-current={definitions ? 'page' : undefined}>
          <Boxes size={16} />
          类型与能力
        </a>
        <a href="#/servers">
          <Server size={16} />
          服务器工具
        </a>
      </nav>
      <ErrorBanner error={catalog.error} retry={catalog.reload} />
      {catalog.loading ? (
        <Loading />
      ) : catalog.error ? null : id ? (
        <NodeInspector
          key={id}
          id={id}
          catalog={catalog.data}
          admin={admin}
          onClose={close}
          reload={reload}
        />
      ) : newNode ? (
        <NewNode
          catalog={catalog.data}
          onClose={close}
          onSaved={(node) => {
            reload();
            navigate('/nodes?nodeId=' + node.id);
          }}
        />
      ) : definitions ? (
        <NodeCatalog catalog={catalog.data} admin={admin} reload={reload} />
      ) : (
        <Section title={'节点 · ' + (data?.total ?? 0)}>
          <ErrorBanner error={resource.error} retry={resource.reload} />
          {resource.loading ? (
            <Loading />
          ) : data?.items.length ? (
            <div className="node-rows">
              {data.items.map((n) => (
                <div className="node-catalog-row" key={n.id}>
                  <a className="node-name" href={'#/nodes?nodeId=' + n.id + '&page=' + page}>
                    <strong>{n.name}</strong>
                    <small>{n.host || n.categoryName}</small>
                  </a>
                  <span>
                    {n.typeName} v{n.typeVersion}
                  </span>
                  <span className="node-dim">
                    {n.groups.map((g) => g.name).join('、') || '未分组'}
                  </span>
                  <span className={'node-badge ' + n.state}>
                    {n.state === 'ACTIVE' ? '启用中' : '已暂停'}
                  </span>
                  <a className="text-link" href={'#/nodes?nodeId=' + n.id + '&page=' + page}>
                    查看
                  </a>
                </div>
              ))}
            </div>
          ) : (
            !resource.error && (
              <Empty
                title="尚无节点"
                description={
                  admin ? '从接入节点开始，或先创建自定义类型。' : '请联系管理员接入节点。'
                }
              />
            )
          )}
          {data && data.total > data.pageSize && (
            <div className="node-toolbar">
              <button
                className="button secondary"
                disabled={page <= 1}
                onClick={() => navigate('/nodes?page=' + (page - 1))}
              >
                上一页
              </button>
              <span>第 {page} 页</span>
              <button
                className="button secondary"
                disabled={page * data.pageSize >= data.total}
                onClick={() => navigate('/nodes?page=' + (page + 1))}
              >
                下一页
              </button>
            </div>
          )}
        </Section>
      )}
    </div>
  );
}
