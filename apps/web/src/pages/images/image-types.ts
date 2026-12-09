export type RegistryConnection = { id: string; name: string; registryUrl: string };
export type ImageAction =
  'PULL' | 'MIGRATE' | 'DELETE' | 'EXPORT' | 'TAG' | 'UNTAG' | 'PUSH' | 'CREATE_CONTAINER';
export type SourceImage = { serverId: string; imageId: string; reference?: string };
export type SubmittedImageTask = {
  id: string;
  name: string;
  reference?: string;
  downloadUrl?: string;
};

export type ArchiveImage = {
  imageId: string;
  tags: string[];
  os: string;
  architecture: string;
  variant?: string;
};

export type ImageArchive = {
  images: ArchiveImage[];
  checksum: string;
  sizeBytes: number;
};

export type ServerImage = {
  imageId: string;
  tags: string[];
  digests: string[];
  size: string;
  createdAt: string;
  artifacts: {
    artifactId: string;
    definitionId: string | null;
    projectName: string;
    reference?: string;
    relation?: 'REGISTERED' | 'MATCHING_REFERENCE';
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
