import { navigate } from '../../api';
import { ErrorBanner, Field, PageHeader } from '../../components';
import type { User } from '../../models';
import { ServerSelect, useBatchTargetResources } from '../operations/CompactTargetPicker';
import { RegistriesPage } from './Registries';
import { RegistryImages } from './RegistryImages';
import { ServerImages } from './ServerImages';
import './image-workspace.css';

const tabs = [
  ['/images', '服务器镜像'],
  ['/images/registry', '仓库镜像'],
  ['/images/registries', '仓库配置'],
] as const;

export default function ImageWorkspace({
  path,
  query,
  user,
}: {
  path: string;
  query: URLSearchParams;
  user: User;
}) {
  const { servers, groups } = useBatchTargetResources(path !== '/images/registries');
  const serverId = query.get('serverId') ?? '';
  const canOperate = user.role !== 'VIEWER';
  return (
    <div className="workbench-stack image-workspace">
      <PageHeader title="镜像管理" description="" />
      <nav aria-label="镜像管理" className="record-tabs">
        {tabs.map(([href, label]) => (
          <a
            key={href}
            href={'#' + href}
            className={path === href ? 'active' : ''}
            aria-current={path === href ? 'page' : undefined}
          >
            {label}
          </a>
        ))}
      </nav>
      <ErrorBanner
        error={servers.error || groups.error}
        retry={() => {
          void servers.reload();
          void groups.reload();
        }}
      />
      {path === '/images/registries' ? (
        <RegistriesPage user={user} />
      ) : path === '/images/registry' ? (
        <RegistryImages
          registryId={query.get('registryId') ?? ''}
          canOperate={canOperate}
          servers={servers.data ?? []}
          groups={groups.data ?? []}
        />
      ) : (
        <>
          <div className="panel image-source-controls">
            <Field label="来源服务器">
              <ServerSelect
                servers={servers.data ?? []}
                groups={groups.data ?? []}
                value={serverId}
                onChange={(event) =>
                  navigate(
                    event.target.value
                      ? '/images?' + new URLSearchParams({ serverId: event.target.value })
                      : '/images',
                  )
                }
              />
            </Field>
          </div>
          {serverId && (
            <ServerImages
              key={serverId}
              serverId={serverId}
              canOperate={canOperate}
              servers={servers.data ?? []}
              groups={groups.data ?? []}
            />
          )}
        </>
      )}
    </div>
  );
}
