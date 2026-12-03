import { unversionedArtifactRepository } from '../execution-graphs/graph-workspace';
import { pipelineSourceRepositories } from '../pipelines/pipeline-node-config';
import type { TaskPayload } from '../tasks/tasks.types';

/** Read resource identities from the execution snapshot, never from scripts or variable values. */
export function taskSourceRepositoryIds(payload: TaskPayload) {
  const plan = payload.simplifiedAction?.plan;
  const module = payload.graphModule;
  const pipeline = payload.pipeline;
  const refs = [
    ...(pipeline?.definition ? pipelineSourceRepositories(pipeline.definition) : []),
    ...(pipeline?.artifactSources ?? []).map(({ repositoryId }) => repositoryId),
    pipeline?.graph?.workspace?.repositoryId,
    pipeline?.graph?.variables?.workspace?.repositoryId,
    pipeline?.graph?.variables?.environmentFile?.repositoryId,
    ...Object.values(pipeline?.graph?.dependencies ?? {}).map(({ repositoryId }) => repositoryId),
    pipeline?.graphReleaseEnvironmentFile?.repositoryId,
    ...(pipeline?.graphReleaseEnvironmentFiles ?? []).map(({ repositoryId }) => repositoryId),
    pipeline?.graphDeployment?.template?.repositoryId,
    module?.source?.repositoryId,
    module?.workspace?.repositoryId,
    module?.variables?.workspace?.repositoryId,
    module?.variables?.environmentFile?.repositoryId,
    module?.environmentFile?.repositoryId,
    ...(plan?.sources ?? []).map(({ source }) => source.repositoryId),
    ...(plan?.workspaceSource?.sources ?? []).map(({ repositoryId }) => repositoryId),
    plan?.dotenv?.repositoryId,
    ...(plan?.environmentFiles ?? []).map(({ repositoryId }) => repositoryId),
  ];
  return [
    ...new Set(refs.filter((id): id is string => !!id && id !== unversionedArtifactRepository)),
  ];
}
