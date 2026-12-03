import type { SshTarget } from '../../infrastructure/ssh/ssh.service';
export const operations = ['PULL', 'DELETE', 'MIGRATE', 'EXPORT'] as const;
export type ImageOperation = (typeof operations)[number];
export type ExportDestination = 'DOWNLOAD' | 'SERVER_DIRECTORY';

export interface ImageOperationSnapshot {
  operation: ImageOperation;
  reference: string;
  imageId?: string;
  source?: SshTarget;
  destinationServerIds?: string[];
  destination?: ExportDestination;
  directory?: string;
  registry?: { id: string; registryUrl: string; credentialId: string | null };
}
export function imageOperationSummary(taskId: string, image: ImageOperationSnapshot) {
  return {
    operation: image.operation,
    reference: image.reference,
    sourceServerId: image.source?.id,
    destination: image.destination,
    directory: image.directory,
    ...(image.source &&
      image.destination === 'DOWNLOAD' && {
        downloadUrl: `/api/v1/images/exports/${taskId}/${image.source.id}`,
      }),
  };
}
