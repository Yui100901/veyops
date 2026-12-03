export type RegistryConnection = { id: string; name: string; registryUrl: string };
export type ImageAction = 'PULL' | 'MIGRATE' | 'DELETE' | 'EXPORT';
export type SourceImage = { serverId: string; imageId: string; reference?: string };
export type SubmittedImageTask = { id: string; reference: string; downloadUrl?: string };

export type ServerImage = {
  imageId: string;
  tags: string[];
  digests: string[];
  size: string;
  createdAt: string;
  artifacts: {
    artifactId: string;
    projectId: string;
    name: string;
    match: 'IDENTITY' | 'TAG_CHANGED';
  }[];
};

export type ImageInventory = {
  serverId: string;
  observedAt: number | null;
  stale: boolean;
  error?: string;
  items: ServerImage[];
};
