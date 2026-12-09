import type { SshTarget } from '../../infrastructure/ssh/ssh.service';
import type { ImageImportPreview } from './offline-image-archive';
export const operations = [
  'PULL',
  'DELETE',
  'MIGRATE',
  'EXPORT',
  'TAG',
  'UNTAG',
  'PUSH',
  'CREATE_CONTAINER',
] as const;
export type ImageOperation = (typeof operations)[number];
export type ExportDestination = 'DOWNLOAD' | 'SERVER_DIRECTORY';

export interface ImageOperationSnapshot {
  operation: ImageOperation | 'IMPORT';
  reference: string;
  imageId?: string;
  newReference?: string;
  container?: ReturnType<typeof import('./container-create').createSpec>;
  archive?: Pick<ImageImportPreview, 'checksum' | 'sizeBytes' | 'images'>;
  engineIds?: Record<string, string>;
  deletionIdentity?: string;
  source?: SshTarget;
  destinationServerIds?: string[];
  destination?: ExportDestination;
  directory?: string;
  registry?: { id: string; registryUrl: string; credentialId: string | null };
}
export const imageOperationLabels: Record<ImageOperationSnapshot['operation'], string> = {
  CREATE_CONTAINER: '创建容器',
  UNTAG: '移除本地标签',
  TAG: '添加本地标签',
  PUSH: '推送仓库标签',
  IMPORT: '导入镜像',
  PULL: '拉取镜像',
  DELETE: '删除镜像',
  MIGRATE: '迁移镜像',
  EXPORT: '导出镜像',
};

export function imageReferenceLabel(reference: string, imageId?: string) {
  if (reference.startsWith('veyops-build/')) {
    const shortId = imageId?.replace(/^sha256:/, '').slice(0, 12);
    return shortId ? '构建镜像 ' + shortId : '构建镜像';
  }
  if (reference.startsWith('sha256:')) return reference.slice(7, 19);
  return reference
    .replace(/:run-([0-9a-f]{8})-[0-9a-f-]{27}$/i, ':run-$1')
    .replace(/(@sha256:[0-9a-f]{12})[0-9a-f]{52}$/i, '$1…');
}

export function imageTaskName(image: ImageOperationSnapshot) {
  const count = image.archive?.images.length ?? 0;
  return (
    imageOperationLabels[image.operation] +
    ' · ' +
    imageReferenceLabel(image.reference, image.imageId) +
    (count > 1 ? ` 等 ${count} 个镜像` : '')
  );
}

export function imageOperationSummary(taskId: string, image: ImageOperationSnapshot) {
  return {
    operation: image.operation,
    reference: image.reference,
    imageId: image.imageId,
    ...(image.container && { containerName: image.container.name }),
    ...(image.newReference && { newReference: image.newReference }),
    ...(image.archive && { archive: image.archive }),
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
