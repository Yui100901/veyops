import { BadRequestException } from '@nestjs/common';
import { normalizeRelativePath } from '../pipelines/pipeline.validation';

export function artifactRelativePath(
  kind: 'DIRECTORY' | 'FILE' | 'DOCKER_IMAGE',
  value?: string | null,
) {
  if (kind === 'DOCKER_IMAGE') {
    if (value != null) throw new BadRequestException('Docker 镜像产物不使用工作区路径');
    return null;
  }
  const input = value?.trim() ?? (kind === 'DIRECTORY' ? '.' : '');
  if (!input || input.length > 1024 || (value != null && /\p{Cc}/u.test(value)))
    throw new BadRequestException('请输入有效的产物相对路径');
  const path = normalizeRelativePath(input);
  if (kind === 'FILE' && path === '.')
    throw new BadRequestException('文件产物需要指定工作区内的文件');
  if (
    path
      .split('/')
      .some((part) => ['.git', '.veyops', '.env'].includes(part) || part.startsWith('.env.'))
  )
    throw new BadRequestException('不能将 Git 元数据、平台管理目录或环境变量文件登记为产物');
  return path;
}
