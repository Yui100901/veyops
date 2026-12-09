import { CreateContainerInput } from './container-create';
import { BadRequestException } from '@nestjs/common';
import { Type } from 'class-transformer';
import {
  ArrayMaxSize,
  ArrayNotEmpty,
  ArrayUnique,
  IsArray,
  IsIn,
  IsOptional,
  IsString,
  IsUUID,
  Matches,
  MaxLength,
  ValidateNested,
  IsObject,
} from 'class-validator';
import { operations, type ImageOperation, type ExportDestination } from './image-operation.types';
import { isDockerRegistryRepository } from '../artifacts/artifact-physical.service';
import { registryAddress } from '../registries/registry-connection';

const imageIdPattern = /^sha256:[a-f0-9]{64}$/;
class SelectedImage {
  @IsUUID() serverId!: string;
  @IsString() @Matches(imageIdPattern) imageId!: string;
  @IsOptional() @IsString() @MaxLength(512) reference?: string;
}
export class ImageOperationDto {
  @IsOptional() @Matches(/^[a-f0-9]{64}$/) deleteReview?: string;
  @IsIn(operations) operation!: ImageOperation;
  @IsOptional()
  @IsArray()
  @ArrayNotEmpty()
  @ArrayMaxSize(20)
  @ValidateNested({ each: true })
  @Type(() => SelectedImage)
  images?: SelectedImage[];
  @IsOptional()
  @IsArray()
  @ArrayNotEmpty()
  @ArrayMaxSize(20)
  @ArrayUnique()
  @IsString({ each: true })
  @MaxLength(512, { each: true })
  references?: string[];
  @IsOptional()
  @IsArray()
  @ArrayNotEmpty()
  @ArrayMaxSize(20)
  @ArrayUnique()
  @IsUUID('all', { each: true })
  targetServerIds?: string[];
  @IsOptional()
  @IsObject()
  @ValidateNested()
  @Type(() => CreateContainerInput)
  container?: CreateContainerInput;
  @IsOptional() @IsString() @MaxLength(512) newReference?: string;
  @IsOptional() @IsUUID() registryId?: string;
  @IsOptional() @IsIn(['DOWNLOAD', 'SERVER_DIRECTORY']) destination?: ExportDestination;
  @IsOptional() @IsString() @MaxLength(1024) directory?: string;
}

const hubAliases = new Set(['docker.io', 'registry-1.docker.io', 'index.docker.io']);
export function dockerRegistryHost(host: string) {
  return hubAliases.has(host) ? 'docker.io' : host;
}

/** Parse a distribution reference. Normalize implicit latest/Hub for identity comparisons. */
export function imageReference(value: string) {
  if (
    typeof value !== 'string' ||
    !value ||
    value.length > 512 ||
    /\s/.test(value) ||
    imageIdPattern.test(value)
  )
    throw new BadRequestException('需要有效的 Docker 镜像仓库与标签或 Digest');
  const [named, digest, ...rest] = value.split('@');
  if (!named || rest.length || (digest !== undefined && !imageIdPattern.test(digest)))
    throw new BadRequestException('镜像 Digest 格式无效');
  const colon = named.lastIndexOf(':');
  const hasTag = colon > named.lastIndexOf('/');
  const tag = hasTag ? named.slice(colon + 1) : undefined;
  if (tag !== undefined && !/^[\w][\w.-]{0,127}$/.test(tag))
    throw new BadRequestException('镜像标签格式无效');
  const path = hasTag ? named.slice(0, colon) : named;
  const parts = path.split('/');
  const first = parts[0]!;
  const explicitHost =
    parts.length > 1 && (first.includes('.') || first.includes(':') || first === 'localhost');
  const host = explicitHost ? dockerRegistryHost(registryAddress(parts.shift()!)) : 'docker.io';
  const repository = parts.join('/');
  if (!isDockerRegistryRepository(repository)) throw new BadRequestException('镜像仓库路径无效');
  const remote =
    host + '/' + (host === 'docker.io' && !repository.includes('/') ? 'library/' : '') + repository;
  return {
    host,
    repository,
    tag,
    digest,
    canonical: remote + (digest ? '@' + digest : ':' + (tag ?? 'latest')),
  };
}

export function validateExportDirectory(path: string) {
  if (
    typeof path !== 'string' ||
    path.length > 1024 ||
    !/^(?:~?\/)[^\u0000-\u001f\u007f\\]*$/.test(path) ||
    path.split('/').some((part) => part === '..' || part === '.')
  )
    throw new BadRequestException('导出目录需为绝对路径或以 ~/ 开头，不能包含相对路径段');
  return path.replace(/\/+$/, '') || '/';
}

export function operationSelections(input: ImageOperationDto) {
  const { operation, images, references, registryId, targetServerIds, directory, destination } =
    input;
  if (input.deleteReview !== undefined && operation !== 'DELETE')
    throw new BadRequestException('只有删除镜像需要确认预览');
  if (
    !operations.includes(operation) ||
    (operation === 'PULL'
      ? !references?.length || images !== undefined
      : !images?.length ||
        references !== undefined ||
        (operation !== 'PUSH' && registryId !== undefined))
  )
    throw new BadRequestException('请选择此操作对应的镜像');
  if (
    operation === 'CREATE_CONTAINER'
      ? !input.container || images?.length !== 1 || targetServerIds !== undefined
      : input.container !== undefined
  )
    throw new BadRequestException('创建容器需要一份镜像和容器配置');
  if (operation === 'TAG') {
    if (
      images?.length !== 1 ||
      !input.newReference ||
      !imageReference(input.newReference).tag ||
      imageReference(input.newReference).digest
    )
      throw new BadRequestException('请选择一个镜像并填写带标签的目的引用');
  } else if (input.newReference !== undefined) throw new BadRequestException('此操作无需新标签');
  if (
    operation === 'PUSH' &&
    (!registryId ||
      images?.some(
        (i) =>
          !i.reference || !imageReference(i.reference).tag || imageReference(i.reference).digest,
      ))
  )
    throw new BadRequestException('推送需要已配置的 Registry 和本地的明确标签');
  if (
    operation === 'UNTAG' &&
    images?.some(
      (i) => !i.reference || !imageReference(i.reference).tag || imageReference(i.reference).digest,
    )
  )
    throw new BadRequestException('请选择要移除的明确标签');
  if ((operation === 'TAG' || operation === 'PUSH' || operation === 'UNTAG') && targetServerIds)
    throw new BadRequestException('此操作只针对来源服务器');
  if ((operation === 'PULL' || operation === 'MIGRATE') && !targetServerIds?.length)
    throw new BadRequestException('请选择目标服务器');
  if (
    operation === 'EXPORT'
      ? !['DOWNLOAD', 'SERVER_DIRECTORY'].includes(destination ?? '')
      : destination !== undefined
  )
    throw new BadRequestException('导出位置无效');
  if (destination === 'SERVER_DIRECTORY') validateExportDirectory(directory!);
  else if (directory !== undefined) throw new BadRequestException('此操作无需目录');
  if (targetServerIds && (operation === 'DELETE' || destination === 'DOWNLOAD'))
    throw new BadRequestException('此操作只针对来源服务器');
  const selections =
    operation === 'PULL'
      ? references!.map((reference) => ({ reference, imageId: undefined, serverId: undefined }))
      : images!.map(({ serverId, imageId, reference }) => ({
          serverId,
          imageId,
          reference: reference ?? imageId,
        }));
  if (
    selections.length > 20 ||
    (targetServerIds?.length ?? 1) > 20 ||
    selections.length * (targetServerIds?.length ?? 1) > 100
  )
    throw new BadRequestException('每批最多 20 个镜像、20 台目标服务器及 100 个组合');
  const keys = new Set<string>();
  for (const item of selections) {
    if (item.imageId !== undefined && !imageIdPattern.test(item.imageId))
      throw new BadRequestException('镜像需要完整的 sha256 Image ID');
    const canonical =
      item.reference === item.imageId ? item.imageId : imageReference(item.reference).canonical;
    const key = (item.serverId ?? '') + '|' + (operation === 'DELETE' ? item.imageId : canonical);
    if (keys.has(key)) throw new BadRequestException('所选镜像重复');
    keys.add(key);
    if (operation === 'MIGRATE' && item.serverId && targetServerIds!.includes(item.serverId))
      throw new BadRequestException('迁移目标不能包含来源服务器');
  }
  return selections;
}
