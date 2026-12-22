import { Boxes, Cpu, Layers3, Network, Plus, Server, Radio } from 'lucide-react';
import type { User } from '../../models';
import { navigate, refreshResourceLists, useResource } from '../../api';
import { ErrorBanner, Loading, PageHeader, RefreshButton } from '../../components';
import { readServerResourceLocation } from '../infrastructure/server-resource-route';
import { NodeCatalog } from './Catalog';
import { NewNode } from './NodeForm';
import { NodeInspector } from './NodeInspector';
import { Directory, nodeHref } from './Directory';
import { DynamicTargets } from './DynamicTargets';
import { NodeGroups } from './NodeGroups';
import { NodeGroupEditor } from './GroupEditor';
import { useCatalog, type NodeGroup } from './model';
import { Gateways } from './Gateways';
import { ProtocolConnectors } from './Connectors';
import './nodes.css';

export function NodesPage({ user, search }: { user: User; search?: string }) {
  const modules = useResource<{ enabled: string[] }>('/modules');
  const enabled = modules.data?.enabled;
  const admin = user.role === 'ADMIN';
  const params = new URLSearchParams(search);
  const catalog = useCatalog();
  const id = params.get('nodeId');
  const create = admin ? params.get('new') : null;
  const editing = admin ? params.get('editGroup') : null;
  const inEditor = !!id || !!editing || !!create;
  const tab = params.get('tab');
  const definitions = tab === 'catalog' && !inEditor;
  const connectors =
    admin &&
    enabled?.some((id) => id === 'mqtt' || id === 'wss') &&
    tab === 'connectors' &&
    !inEditor;
  const gateways = admin && enabled?.includes('https') && tab === 'gateways' && !inEditor;
  const canTarget = user.role !== 'VIEWER' && enabled?.includes('actions');
  const dynamic = tab === 'dynamic' && canTarget && !inEditor;
  const showGroups = tab === 'groups';
  const groups = useResource<NodeGroup[]>(
    !definitions && !gateways && !connectors && !id ? '/node-groups' : null,
  );
  const group = groups.data?.find((g) => g.id === editing);
  const [list, types, allGroups] = ['#/nodes', '#/nodes?tab=catalog', '#/nodes?tab=groups'];
  const reload = () => {
    void catalog.reload();
    refreshResourceLists('/nodes');
    void groups.reload();
  };
  const to = (change: Record<string, string | undefined>) =>
    navigate(nodeHref(params, change).slice(1));
  const close = () => to({ nodeId: undefined, new: undefined, editGroup: undefined });
  const edit = admin ? (g: NodeGroup) => to({ editGroup: g.id }) : undefined;
  const { returnPath } = readServerResourceLocation(search);
  const primary = showGroups && !definitions ? 'group' : 'node';
  function content() {
    if (catalog.loading) return <Loading />;
    if (catalog.error) return <ErrorBanner error={catalog.error} retry={catalog.reload} />;
    if (id)
      return (
        <NodeInspector
          key={id}
          id={id}
          catalog={catalog.data}
          admin={admin}
          enabled={enabled ?? []}
          onClose={close}
          reload={reload}
        />
      );
    if (create === 'node')
      return (
        <NewNode
          catalog={catalog.data}
          onClose={close}
          onSaved={(node) => to({ new: undefined, nodeId: node.id, tab: undefined })}
        />
      );
    if (connectors)
      return (
        <ProtocolConnectors
          key={search}
          enabled={enabled ?? []}
          protocol={params.get('protocol')}
          endpointId={params.get('endpointId')}
        />
      );
    if (gateways) return <Gateways catalog={catalog.data} gatewayId={params.get('gatewayId')} />;
    if (definitions) return <NodeCatalog catalog={catalog.data} admin={admin} reload={reload} />;
    if (groups.loading || (!groups.error && !groups.data)) return <Loading />;
    if (groups.error) return <ErrorBanner error={groups.error} retry={groups.reload} />;
    if (dynamic)
      return (
        <DynamicTargets
          catalog={catalog.data}
          groups={groups.data ?? []}
          admin={admin}
          params={params}
        />
      );
    if (editing && !group)
      return <ErrorBanner error="分组已失效，请返回节点组重新选择。" retry={groups.reload} />;
    if (create === 'group' || editing)
      return (
        <NodeGroupEditor
          key={editing ?? 'new'}
          group={group}
          onClose={close}
          onSaved={(saved) => {
            void groups.reload();
            to({
              new: undefined,
              editGroup: undefined,
              groupId: showGroups ? undefined : saved.id,
            });
          }}
        />
      );
    if (showGroups)
      return <NodeGroups groups={groups.data ?? []} edit={edit} reload={groups.reload} />;
    return (
      <Directory
        key={search}
        params={params}
        catalog={catalog.data}
        groups={groups.data ?? []}
        edit={edit}
      />
    );
  }
  return (
    <div className="nodes">
      <PageHeader
        title="节点管理"
        description="管理服务器、物联设备和其他可控制或上报数据的对象。"
        action={
          !inEditor &&
          !gateways &&
          !dynamic &&
          !connectors && (
            <div className="node-actions">
              <RefreshButton onClick={reload} />
              {admin && (
                <button className="button primary" onClick={() => to({ new: primary })}>
                  <Plus size={17} />
                  {primary === 'group' ? '新建节点组' : '接入节点'}
                </button>
              )}
            </div>
          )
        }
      />
      {returnPath && (
        <a className="back-link" href={'#' + returnPath}>
          ← 返回来源
        </a>
      )}
      <nav className="node-nav" aria-label="节点管理">
        <a
          href={list}
          aria-current={
            !dynamic && !connectors && !gateways && !definitions && !showGroups ? 'page' : undefined
          }
        >
          <Cpu size={16} />
          节点列表
        </a>
        <a href={allGroups} aria-current={showGroups ? 'page' : undefined}>
          <Layers3 size={16} />
          节点组
        </a>
        {canTarget && (
          <a href="#/nodes?tab=dynamic" aria-current={dynamic ? 'page' : undefined}>
            <Network size={16} />
            动态群控
          </a>
        )}
        <a href={types} aria-current={definitions ? 'page' : undefined}>
          <Boxes size={16} />
          类型与能力
        </a>
        {admin && enabled?.some((id) => id === 'mqtt' || id === 'wss') && (
          <a href="#/nodes?tab=connectors" aria-current={connectors ? 'page' : undefined}>
            <Radio size={16} />
            协议接入
          </a>
        )}
        {admin && enabled?.includes('https') && (
          <a href="#/nodes?tab=gateways" aria-current={gateways ? 'page' : undefined}>
            <Network size={16} />
            受管网关
          </a>
        )}
        {enabled?.includes('servers') && (
          <a href="#/servers">
            <Server size={16} />
            服务器工具
          </a>
        )}
      </nav>
      {content()}
    </div>
  );
}
