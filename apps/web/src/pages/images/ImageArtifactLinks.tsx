import { deliveryPath } from '../delivery/delivery-route';

export type ImageArtifactLink = {
  artifactId: string;
  definitionId: string | null;
  projectId: string;
  projectName: string;
  name: string;
};

export function ImageArtifactLinks({ artifacts }: { artifacts: ImageArtifactLink[] }) {
  if (!artifacts.length) return <>—</>;
  const groups = new Map<string, ImageArtifactLink[]>();
  for (const artifact of artifacts) {
    const key = artifact.projectId + '/' + (artifact.definitionId ?? artifact.artifactId);
    const versions = groups.get(key);
    if (versions) versions.push(artifact);
    else groups.set(key, [artifact]);
  }
  return (
    <ul className="image-relationships" aria-label="关联产物">
      {[...groups.values()].map((versions) => {
        const first = versions[0];
        const scope = first.definitionId
          ? { artifactDefinitionId: first.definitionId }
          : { recordId: first.artifactId };
        return (
          <li key={first.artifactId}>
            <a className="text-link" href={'#' + deliveryPath(first.projectId, 'artifacts', scope)}>
              {first.projectName} / {first.name}
            </a>
            {versions.length > 1 && <small>{versions.length} 个版本</small>}
          </li>
        );
      })}
    </ul>
  );
}
