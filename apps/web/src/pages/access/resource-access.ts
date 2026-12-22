import type { EntryParameter } from '../execution-graph/simplified-flow';
export interface Resource {
  id: string;
  name: string;
}

export type ArtifactInput = {
  parameterId: string;
  definitionId: string;
  name: string;
  required: boolean;
  hasDefault: boolean;
};

export interface PublishedFlow extends Resource {
  requiresScene?: boolean;
  scenes?: {
    id: string;
    name: string;
    revision: number;
    serverId?: string;
    environmentId?: string;
  }[];
  deployOnly?: boolean;
  artifactInputs?: ArtifactInput[];
  parameters?: EntryParameter[];
  version: number;
}

export interface ReleaseEnvironment extends Resource {
  protected?: boolean;
  projectId: string;
  revision: string;
  flowIds: string[];
  serverIds: string[];
}

export interface ResourceCatalog {
  projects: (Resource & { flows: PublishedFlow[] })[];
  servers: Resource[];
  environments: ReleaseEnvironment[];
}

export interface ResourceScope {
  restricted: boolean;
  revision: string;
  projectIds: string[];
  serverIds: string[];
  commandServerIds: string[];
  environmentIds: string[];
  historyEnvironmentIds?: string[];
  runEnvironmentIds: string[];
}

export function resourceName(resources: Resource[], id: string) {
  return resources.find((item) => item.id === id)?.name ?? '已不可用';
}
