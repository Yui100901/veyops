import { useContext } from 'react';
import { refreshResourceLists } from '../../api';
import { ResourceCreateLink } from '../../ResourceCreateLink';
import type { ProjectDetail } from '../../models';
import { projectResourcePath } from '../projects/project-workspace-route';
import { GraphResourceContext } from './graph-resource-context';

const actions = {
  repositories: '添加项目仓库',
  services: '添加项目服务',
  'environment-sets': '新建变量集合',
};

export function GraphCreateResourceLink({
  project,
  resource,
  onReturn,
}: {
  project: ProjectDetail;
  resource: keyof typeof actions;
  onReturn?: () => void;
}) {
  const context = useContext(GraphResourceContext);
  if (!context || context.role === 'VIEWER' || !project.id || project.archived) return null;
  const target = resource === 'environment-sets' ? { environmentSetId: 'new' } : { panel: 'new' };
  return (
    <ResourceCreateLink
      href={'#' + projectResourcePath(project.id, { resource, ...target })}
      onReturn={
        onReturn ??
        (resource === 'environment-sets'
          ? () =>
              refreshResourceLists(`/projects/${encodeURIComponent(project.id)}/environment-sets`)
          : context.reload)
      }
    >
      {actions[resource]}
    </ResourceCreateLink>
  );
}
