export const artifactEnvironmentPrefix = 'VEYOPS_ARTIFACT_';

export function artifactEnvironmentVariable(slug: string) {
  return artifactEnvironmentPrefix + slug.toUpperCase().replace(/[^A-Z0-9]+/g, '_');
}

export function legacyArtifactEnvironmentVariable(key: string) {
  return artifactEnvironmentPrefix + key;
}

export function artifactEnvironmentNames(slug: string, legacyKey?: string) {
  const environmentVariable = artifactEnvironmentVariable(slug);
  const alias = legacyKey && legacyArtifactEnvironmentVariable(legacyKey);
  return {
    environmentVariable,
    legacyEnvironmentVariable: alias && alias !== environmentVariable ? alias : undefined,
  };
}
