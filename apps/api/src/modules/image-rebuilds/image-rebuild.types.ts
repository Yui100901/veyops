import type { BuildRecipe } from './build-source';
import type { GraphCheckoutSnapshot } from '../projects/repository-metadata.service';
import type { HistoricalWorkspace } from '../artifacts/artifacts.service';
import type { BuildArgChange, BuildArgRef } from './build-args';

export interface RebuildPlan {
  buildArgChanges?: BuildArgChange[];
  buildArgsRecorded?: boolean;
  runId: string;
  projectId: string;
  projectSlug: string;
  serviceId: string;
  artifactId?: string;
  oldImageId?: string;
  oldReference?: string;
  oldDigest?: string;
  definitionId?: string;
  name?: string;
  serverId?: string;
  engineId: string;
  platform: string;
  mode: 'GIT' | 'WORKSPACE';
  recipe: BuildRecipe;
  checkouts: { path: string; pin: GraphCheckoutSnapshot }[];
  workspace?: HistoricalWorkspace & { fingerprint: string };
  contextSha: string;
  sourceDigest: string;
  bytes: number;
  reference: string;
}
export type RebuildRequest = {
  buildArgs?: BuildArgRef[];
  artifactId?: string;
  serverId?: string;
  imageId?: string;
  definitionId?: string;
  mode?: 'GIT' | 'WORKSPACE';
  workspaceId?: string;
  repositoryId?: string;
  revision?: string;
  revisionType?: 'BRANCH' | 'TAG' | 'COMMIT';
  contextPath?: string;
  dockerfile?: string;
};
