import { ArrowLeft, Settings2 } from 'lucide-react';
import { navigate, refreshResourceLists, useResource } from '../../api';
import { ErrorBanner, Field, PageHeader } from '../../components';
import { ResourceCreateLink } from '../../ResourceCreateLink';
import type { Server, User } from '../../models';
import { organizeServers, useBatchTargetResources } from '../operations/CompactTargetPicker';
import { RegistriesPage } from './Registries';
import { RegistryBrowser } from './RegistryImages';
import { ServerImages } from './ServerImages';
import type { RegistryConnection } from './image-types';
import './image-workspace.css';

function serverOptions(servers: Server[]) {
  return servers.map(({ id, name, host }) => (
    <option key={id} value={'server:' + id}>
      {name} · {host}
    </option>
  ));
}

export default function ImageWorkspace({
  path,
  query,
  user,
}: {
  path: string;
  query: URLSearchParams;
  user: User;
}) {
  const configuring = path === '/images/registries';
  const { servers, groups } = useBatchTargetResources(!configuring);
  const registries = useResource<RegistryConnection[]>(configuring ? null : '/registries');
  const registryId = query.get('registryId') ?? '';
  const serverId = registryId ? '' : (query.get('serverId') ?? '');
  const imageId = query.get('imageId') ?? '';
  const source = registryId ? 'registry:' + registryId : serverId ? 'server:' + serverId : '';
  const registry = registries.data?.find(({ id }) => id === registryId);
  const { sections, ungrouped, byId } = organizeServers(servers.data ?? [], groups.data ?? []);
  const missing = source && !(registryId ? registry : byId.has(serverId));
  const loadingSource = registryId ? registries.loading : servers.loading;
  const sourceQuery = new URLSearchParams(query);
  sourceQuery.delete('new');
  const selectionQuery = sourceQuery.size ? '?' + sourceQuery.toString() : '';
  const canOperate = user.role !== 'VIEWER';
  if (configuring)
    return (
      <div className="workbench-stack image-workspace">
        <PageHeader
          title="仓库配置"
          description=""
          action={
            <a className="button secondary" href={'#/images' + selectionQuery}>
              <ArrowLeft size={16} /> 返回镜像管理
            </a>
          }
        />
        <RegistriesPage user={user} initialCreate={query.get('new') === 'registry'} />
      </div>
    );
  return (
    <div className="workbench-stack image-workspace">
      <PageHeader
        title="镜像管理"
        description=""
        action={
          <div className="row-actions">
            {canOperate && (
              <a className="button secondary" href={'#/images/fleet' + selectionQuery}>
                批量作业与回收
              </a>
            )}
            {canOperate && (
              <a
                className="button secondary"
                href={'#/images/app-transfers' + (serverId ? '?serverId=' + serverId : '')}
              >
                应用备份与迁移
              </a>
            )}
            <a className="button secondary" href={'#/images/registries' + selectionQuery}>
              <Settings2 size={16} /> 仓库配置
            </a>
          </div>
        }
      />
      <div className="panel image-source-controls">
        <Field label="来源">
          <select
            value={source}
            onChange={({ target: { value } }) => {
              const [type, id] = value.split(':');
              navigate(
                id
                  ? '/images?' +
                      new URLSearchParams({
                        [type === 'registry' ? 'registryId' : 'serverId']: id,
                      })
                  : '/images',
              );
            }}
          >
            <option value="">选择服务器或镜像仓库</option>
            {missing && (
              <option value={source}>{loadingSource ? '正在加载来源…' : '来源不可用'}</option>
            )}
            {sections
              .filter(({ members }) => members.length > 0)
              .map(({ id, name, members }) => (
                <optgroup key={id} label={'服务器 · ' + name}>
                  {serverOptions(members)}
                </optgroup>
              ))}
            {ungrouped.length > 0 && (
              <optgroup label="服务器 · 未分组">{serverOptions(ungrouped)}</optgroup>
            )}
            {Boolean(registries.data?.length) && (
              <optgroup label="镜像仓库">
                {registries.data?.map(({ id, name, registryUrl }) => (
                  <option key={id} value={'registry:' + id}>
                    {name} · {registryUrl}
                  </option>
                ))}
              </optgroup>
            )}
          </select>
        </Field>
        <ResourceCreateLink
          href="#/servers?new=server"
          adminOnly
          onReturn={() => refreshResourceLists('/servers')}
        >
          接入服务器
        </ResourceCreateLink>
        <ResourceCreateLink
          href="#/images/registries?new=registry"
          adminOnly
          onReturn={() => refreshResourceLists('/registries')}
        >
          添加镜像仓库
        </ResourceCreateLink>
      </div>
      <ErrorBanner
        error={servers.error || groups.error || registries.error}
        retry={() => {
          void servers.reload();
          void groups.reload();
          void registries.reload();
        }}
      />
      {registry && (
        <RegistryBrowser
          key={registry.id}
          registry={registry}
          repository={query.get('repository') ?? undefined}
          tag={query.get('tag') ?? undefined}
          tagAfter={query.get('after') ?? undefined}
          canOperate={canOperate}
          servers={servers.data ?? []}
          groups={groups.data ?? []}
        />
      )}
      {serverId && byId.has(serverId) && (
        <ServerImages
          key={JSON.stringify([serverId, imageId, query.get('diagnose'), query.get('containerId')])}
          diagnoseOnOpen={query.get('diagnose') === '1'}
          containerId={query.get('containerId') || undefined}
          serverId={serverId}
          imageId={imageId}
          canOperate={canOperate}
          servers={servers.data ?? []}
          groups={groups.data ?? []}
        />
      )}
    </div>
  );
}
