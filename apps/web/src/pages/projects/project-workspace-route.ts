import { deliveryPath, deliveryTabs, type DeliveryTab } from '../delivery/delivery-route';
import { readWorkspaceOrigin } from '../../workspace-navigation';
import {
  graphResourcePanel,
  graphWorkbenchPath,
  type GraphPane,
  type GraphStartLocation,
} from '../execution-graph/graph-workbench-context';

export const projectCreationPath = '/projects/new';

export const projectEntries = {
  overview: '概览',
  links: '资源',
  scenes: '场景',
  graph: '执行图',
  operations: '项目操作',
  triggers: '触发器',
  variables: '变量',
  environments: '环境',
  services: '服务',
  artifacts: '产物',
  repositories: '仓库',
  'environment-sets': '变量集合',
  monitors: '监控',
  permissions: '权限',
  configuration: '项目配置',
} as const;

export const projectResources = {
  repositories: '仓库',
  services: '服务',
  'environment-sets': '变量集合',
} as const;

type Entry = keyof typeof projectEntries;
export type ResourceKind = keyof typeof projectResources | 'environments';
export type ProjectScope = {
  serviceId?: string;
  environmentId?: string;
  origin?: string;
  originQuery?: string;
};
export type GraphResourceReturn = {
  graphPane?: GraphPane;
  graphVersion?: string;
  graphNode?: string;
  graphFlow?: string;
  graphStart?: string;
  graphField?: string;
  graphServiceId?: string;
  graphEnvironmentId?: string;
  graphResourcePanel?: string;
};
export type ResourceLocation = ProjectScope &
  GraphResourceReturn & {
    resource?: ResourceKind;
    repositoryId?: string;
    environmentSetId?: string;
    panel?: string;
    probe?: string;
  };

export function projectResourcePath(id: string, location: ResourceLocation = {}) {
  const { resource, ...query } = location;
  if (!resource) return projectGraphPath(id, query);
  const params = new URLSearchParams();
  for (const [key, value] of Object.entries(query)) if (value) params.set(key, value);
  return `/projects/${encodeURIComponent(id)}/${resource}${params.size ? '?' + params : ''}`;
}

export function graphSetupResourceHref(
  id: string,
  origin: GraphStartLocation,
  destination: Pick<
    ResourceLocation,
    'resource' | 'repositoryId' | 'serviceId' | 'environmentId' | 'environmentSetId' | 'panel'
  >,
) {
  return (
    '#' +
    projectResourcePath(id, {
      ...destination,
      origin: origin.origin,
      originQuery: origin.originQuery,
      graphPane: 'run',
      graphVersion: origin.version?.toString(),
      graphStart: origin.start,
      graphField: origin.field,
      graphServiceId: origin.serviceId,
      graphEnvironmentId: origin.environmentId,
      graphResourcePanel: origin.resourcePanel,
    })
  );
}

export function graphResourceReturnHref(
  id: string,
  context: GraphResourceReturn,
  origin?: string,
  originQuery?: string,
) {
  const version = Number(context.graphVersion);
  return (
    '#' +
    graphWorkbenchPath(id, {
      origin,
      originQuery,
      pane: context.graphPane,
      version: Number.isSafeInteger(version) && version > 0 ? version : undefined,
      node: context.graphNode,
      flow: context.graphFlow,
      start: context.graphPane === 'run' ? (context.graphStart ?? context.graphFlow) : undefined,
      field: context.graphField,
      serviceId: context.graphServiceId,
      environmentId: context.graphEnvironmentId,
      resourcePanel: graphResourcePanel(context.graphResourcePanel),
    })
  );
}

export function projectGraphPath(
  id: string,
  location: ProjectScope & { start?: string; run?: string; pane?: string; quick?: 'deploy' } = {},
) {
  const params = new URLSearchParams();
  for (const [key, value] of Object.entries(location)) if (value) params.set(key, value);
  return `/projects/${encodeURIComponent(id)}/execution-graph${params.size ? '?' + params : ''}`;
}

export function readProjectWorkspace(path: string, search?: string) {
  if (path === projectCreationPath) return;
  const match = /^\/projects\/([\w-]+)(?:\/([\w-]+))?$/.exec(path);
  if (!match) return;
  const [, id, section] = match;
  const params = new URLSearchParams(search);
  const scope: ProjectScope = {
    ...readWorkspaceOrigin(params),
    serviceId: params.get('serviceId') || undefined,
    environmentId: params.get('environmentId') || undefined,
  };
  const rawResource = params.get('resource') ?? '';
  const legacyConfig = params.get('section') === 'deployment';
  const isResource = (value?: string): value is ResourceKind =>
    value === 'environments' || Boolean(value && Object.hasOwn(projectResources, value));
  // Read both resource tabs and links created before resources had dedicated routes.
  const resource = isResource(section)
    ? section
    : !section || section === 'resources'
      ? isResource(rawResource)
        ? rawResource
        : legacyConfig
          ? 'services'
          : undefined
      : undefined;
  const graphPane = params.get('graphPane');
  const location: ResourceLocation = {
    ...scope,
    resource,
    repositoryId: params.get('repositoryId') || undefined,
    probe: params.get('probe') || undefined,
    environmentSetId: params.get('environmentSetId') || undefined,
    panel: params.get('panel') || (legacyConfig && scope.environmentId ? 'settings' : undefined),
    graphPane:
      graphPane === 'draft' || graphPane === 'published' || graphPane === 'run'
        ? graphPane
        : undefined,
    graphVersion: params.get('graphVersion') || undefined,
    graphNode: params.get('graphNode') || undefined,
    graphFlow: params.get('graphFlow') || undefined,
    graphStart: params.get('graphStart') || undefined,
    graphField: params.get('graphField') || undefined,
    graphServiceId: params.get('graphServiceId') || undefined,
    graphEnvironmentId: params.get('graphEnvironmentId') || undefined,
    graphResourcePanel: params.get('graphResourcePanel') || undefined,
  };
  let entry: Entry = 'graph';
  let tab: DeliveryTab = 'artifacts';
  if (resource) entry = resource;
  else if (section === 'execution-graph' || section === 'ai') entry = 'graph';
  else if (section && Object.hasOwn(projectEntries, section) && section !== 'artifacts')
    entry = section as Entry;
  else if (section === 'delivery' || (section && Object.hasOwn(deliveryTabs, section))) {
    entry = 'artifacts';
    const selected = section === 'delivery' ? params.get('tab') || '' : section;
    if (Object.hasOwn(deliveryTabs, selected)) tab = selected as DeliveryTab;
  } else if (section && section !== 'resources') return;
  return { id, entry, tab, search, location };
}

export function projectEntryPath(id: string, entry: Entry, scope: ProjectScope) {
  if (entry === 'graph') return projectGraphPath(id, scope);
  if (entry === 'artifacts') return deliveryPath(id, 'artifacts', scope);
  if (
    entry !== 'environments' &&
    entry !== 'services' &&
    entry !== 'repositories' &&
    entry !== 'environment-sets'
  ) {
    const params = new URLSearchParams();
    if (scope.origin) params.set('origin', scope.origin);
    if (scope.originQuery) params.set('originQuery', scope.originQuery);
    return `/projects/${encodeURIComponent(id)}/${entry}${params.size ? '?' + params : ''}`;
  }
  return projectResourcePath(id, {
    origin: scope.origin,
    originQuery: scope.originQuery,
    resource: entry,
  });
}
