import type { ArtifactSource } from '../artifacts/artifact-sources';
import type { PipelineSnapshot } from '../pipelines/pipeline.types';
import type { BuildArgPin } from './build-args';

export interface BuildInputs {
  buildArgs?: BuildArgPin[];
  contextPath: string;
  dockerfile: string;
  digest?: string;
}
export interface BuildRecipe extends BuildInputs {
  sources: ArtifactSource[];
  registryId?: string;
  isolated: boolean;
  workspaceRunId?: string;
  workspaceArtifactId?: string;
  credentialRefs?: string[];
}
export function recipeFromBuild(snapshot: PipelineSnapshot, inputs: BuildInputs): BuildRecipe {
  return {
    ...inputs,
    sources: snapshot.artifactSources ?? [
      { repositoryId: snapshot.definition.repositoryId, commitSha: snapshot.commitSha, path: '.' },
    ],
    isolated: snapshot.definition.buildLocation === 'MANAGER' && Boolean(snapshot.graphAutomation),
    registryId: snapshot.definition.registryId,
    workspaceRunId: snapshot.graph?.runId,
    credentialRefs: [
      ...new Set(
        [
          snapshot.repository?.credentialId,
          snapshot.registry?.credentialId,
          ...Object.values(snapshot.nodeSources ?? {}).map((s) => s.credentialId),
        ].filter((id): id is string => Boolean(id)),
      ),
    ],
  };
}
