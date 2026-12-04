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
export const imageOperationLabels: Record<ImageOperation, string> = {
  PULL: '拉取镜像',
  DELETE: '删除镜像',
  MIGRATE: '迁移镜像',
  EXPORT: '导出镜像',
};

export function imageTaskName(image: ImageOperationSnapshot) {
  const { reference } = image;
  const shortId = (image.imageId ?? '').replace(/^sha256:/, '').slice(0, 12);
  let label = reference;
  if (reference.startsWith('veyops-build/')) {
    label = shortId ? '构建镜像 ' + shortId : '构建镜像';
  } else if (reference.startsWith('sha256:')) {
    label = reference.slice(7, 19);
  } else {
    label = reference
      .replace(/:run-([0-9a-f]{8})-[0-9a-f-]{27}$/i, ':run-$1')
      .replace(/(@sha256:[0-9a-f]{12})[0-9a-f]{52}$/i, '$1…');
  }
  return imageOperationLabels[image.operation] + ' · ' + label;
}

export function imageOperationSummary(taskId: string, image: ImageOperationSnapshot) {
  return {
    operation: image.operation,
    reference: image.reference,
    imageId: image.imageId,
    sourceServerName: image.source?.name,
    sourceServerId: image.source?.id,
    destination: image.destination,
    directory: image.directory,
    ...(image.source &&
      image.destination === 'DOWNLOAD' && {
        downloadUrl: `/api/v1/images/exports/${taskId}/${image.source.id}`,
      }),
  };
}
