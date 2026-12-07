import { ConflictException, NotFoundException, StreamableFile } from '@nestjs/common';
import { constants } from 'node:fs';
import { link, mkdir, open, realpath, unlink } from 'node:fs/promises';
import { join, relative } from 'node:path';
import { dataDirectory } from '../../core/config';

export const imageExportSuffix = '.image.tar.gz';
export async function taskImageFilePath(
  taskId: string,
  logKey: string | null,
  suffix: '.image.tar.gz' | '.image-import.tar',
  create: boolean,
) {
  const parts = logKey?.split('/');
  if (
    !parts ||
    parts.length !== 4 ||
    parts[0] !== 'logs' ||
    !/^\d{4}$/.test(parts[1]!) ||
    !/^(?:0[1-9]|1[0-2])$/.test(parts[2]!) ||
    parts[3] !== taskId + '.log' ||
    !/^[a-f0-9-]{36}$/.test(taskId)
  )
    throw new NotFoundException('镜像任务记录不存在');
  let dir = await realpath(dataDirectory);
  for (const part of parts.slice(0, -1)) {
    dir = join(dir, part);
    if (create) await mkdir(dir, { recursive: true, mode: 0o700 });
    const resolved = await realpath(dir).catch(() => undefined);
    if (!resolved || relative(dir, resolved) !== '')
      throw new ConflictException('镜像任务目录无效');
  }
  return join(dir, parts[3] + suffix);
}

export async function saveImageExport(
  taskId: string,
  logKey: string | null,
  download: (path: string) => Promise<void>,
) {
  const path = await taskImageFilePath(taskId, logKey, imageExportSuffix, true);
  const partial = path + '.part';
  const file = await open(partial, 'wx', 0o600);
  await file.close();
  try {
    await download(partial);
    await link(partial, path);
  } finally {
    await unlink(partial);
  }
}

export async function readImageExport(taskId: string, logKey: string | null, filename: string) {
  const path = await taskImageFilePath(taskId, logKey, imageExportSuffix, false);
  const file = await open(path, constants.O_RDONLY | (constants.O_NOFOLLOW || 0)).catch(() => null);
  if (!file) throw new NotFoundException('镜像导出文件不存在');
  try {
    const info = await file.stat();
    if (
      !info.isFile() ||
      info.nlink !== 1 ||
      info.size === 0 ||
      relative(path, await realpath(path)) !== ''
    )
      throw new ConflictException('镜像导出文件无效');
    return new StreamableFile(file.createReadStream(), {
      type: 'application/gzip',
      length: info.size,
      disposition: 'attachment; filename="' + filename + '"',
    });
  } catch (error) {
    await file.close();
    throw error;
  }
}
