import {
  BadRequestException,
  ConflictException,
  GoneException,
  NotFoundException,
  PayloadTooLargeException,
  ServiceUnavailableException,
} from '@nestjs/common';
import { createHash, randomUUID } from 'node:crypto';
import { createReadStream, createWriteStream } from 'node:fs';
import {
  link,
  lstat,
  mkdir,
  open,
  readFile,
  readdir,
  realpath,
  rmdir,
  unlink,
  writeFile,
} from 'node:fs/promises';
import { join, relative } from 'node:path';
import { Readable, Transform } from 'node:stream';
import { pipeline } from 'node:stream/promises';
import { createGunzip } from 'node:zlib';
import { dataDirectory } from '../../core/config';
import {
  inspectDockerSave,
  maxExpandedArchiveBytes,
  type ArchivedImage,
} from './docker-save-archive';
import { taskImageFilePath } from './image-export-file';

export const IMAGE_IMPORT_MAX_BYTES = 2 * 1024 ** 3;
export const imageImportSuffix = '.image-import.tar';
const previewLifetime = 30 * 60 * 1000;
const abandonedUploadLifetime = 6 * 60 * 60 * 1000;
const uuid = /^[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}$/;
const active = new Set<string>();
let nextSweep: ReturnType<typeof setTimeout> | undefined;

interface Context {
  userId: string;
  serverId: string;
  targetHash: string;
}
export interface ImageImportPreview {
  engineId?: string;
  uploadId: string;
  targetHash: string;
  checksum: string;
  expiresAt: number;
  sizeBytes: number;
  images: ArchivedImage[];
}

function absent(error: unknown) {
  return (error as NodeJS.ErrnoException)?.code === 'ENOENT';
}

async function previewRoot(create: boolean) {
  if (create) await mkdir(dataDirectory, { recursive: true });
  const root = join(await realpath(dataDirectory), 'image-import-previews');
  if (create) await mkdir(root, { recursive: true, mode: 0o700 });
  if (relative(root, await realpath(root)) !== '') throw new ConflictException('镜像预览目录无效');
  return root;
}

async function removePreview(dir: string) {
  // Remove only files created by this store, never follow a directory link.
  const entry = await lstat(dir).catch((error) => {
    if (!absent(error)) throw error;
  });
  if (!entry?.isDirectory() || entry.isSymbolicLink()) return;
  for (const filename of ['preview.json', 'archive', 'expanded.tar']) {
    await unlink(join(dir, filename)).catch((error) => {
      if (!absent(error)) throw error;
    });
  }
  await rmdir(dir).catch((error) => {
    if (!absent(error)) throw error;
  });
}

export async function cleanupImageImportPreviews() {
  const root = await previewRoot(false).catch((error) => {
    if (!absent(error)) throw error;
  });
  if (!root) return;
  let remaining = false;
  for (const entry of await readdir(root, { withFileTypes: true })) {
    if (!uuid.test(entry.name) || !entry.isDirectory()) continue;
    remaining = true;
    if (active.has(entry.name)) continue;
    const dir = join(root, entry.name);
    const completed = await lstat(join(dir, 'preview.json')).catch((error) => {
      if (!absent(error)) throw error;
    });
    const info =
      completed ??
      (await lstat(dir).catch((error) => {
        if (!absent(error)) throw error;
      }));
    if (
      info &&
      info.mtimeMs + (completed ? previewLifetime : abandonedUploadLifetime) <= Date.now()
    )
      await removePreview(dir);
  }
  if (remaining) scheduleSweep();
}

// Timers are unreferenced so cleanup cannot hold an API or worker process open.
function scheduleSweep() {
  if (nextSweep) return;
  nextSweep = setTimeout(() => {
    nextSweep = undefined;
    void cleanupImageImportPreviews().catch(() => scheduleSweep());
  }, 60_000);
  nextSweep.unref();
}

async function receive(input: Readable, output: string) {
  const file = await open(output, 'wx', 0o600);
  const hash = createHash('sha256');
  let sizeBytes = 0;
  let signature = Buffer.alloc(0);
  try {
    // Keep the HTTP request socket writable for an explicit 413 response even
    // when a chunked request exceeds the limit.
    for await (const data of input.iterator({ destroyOnReturn: false })) {
      const chunk = Buffer.isBuffer(data) ? data : Buffer.from(data);
      sizeBytes += chunk.length;
      if (sizeBytes > IMAGE_IMPORT_MAX_BYTES) {
        input.resume();
        throw new PayloadTooLargeException('镜像归档不能超过 2 GiB');
      }
      if (signature.length < 2)
        signature = Buffer.concat([signature, chunk.subarray(0, 2 - signature.length)]);
      hash.update(chunk);
      await file.writeFile(chunk);
    }
  } finally {
    await file.close();
  }
  if (!sizeBytes) throw new BadRequestException('镜像归档为空');
  return {
    checksum: hash.digest('hex'),
    sizeBytes,
    gzip: signature.equals(Buffer.from([0x1f, 0x8b])),
  };
}

async function expandGzip(path: string, output: string) {
  let bytes = 0;
  const limit = new Transform({
    transform(chunk: Buffer, _enc, cb) {
      bytes += chunk.length;
      if (bytes > maxExpandedArchiveBytes)
        return cb(new PayloadTooLargeException('镜像 tar 解压后不能超过 8 GiB'));
      cb(null, chunk);
    },
  });
  try {
    await pipeline(
      createReadStream(path),
      createGunzip(),
      limit,
      createWriteStream(output, { flags: 'wx', mode: 0o600 }),
    );
  } catch (error) {
    if (String((error as NodeJS.ErrnoException).code).startsWith('Z_'))
      throw new BadRequestException('gzip 镜像归档损坏或不完整');
    throw error;
  }
}

export async function stageImageImport<T extends { engineId: string }>(
  input: Readable,
  context: Context,
  assess?: (images: ArchivedImage[]) => Promise<T>,
) {
  if (active.size >= 2) throw new ServiceUnavailableException('已有镜像正在校验，请稍后重试');
  const uploadId = randomUUID();
  active.add(uploadId);
  let dir: string | undefined;
  try {
    const root = await previewRoot(true);
    await cleanupImageImportPreviews();
    if ((await readdir(root)).length >= 16)
      throw new ServiceUnavailableException('暂存的镜像预览已满，请在预览过期后重试');
    const owned = join(root, uploadId);
    await mkdir(owned, { mode: 0o700 });
    dir = owned;
    const archive = join(dir, 'archive');
    const { sizeBytes, checksum, gzip } = await receive(input, archive);
    const expanded = join(dir, 'expanded.tar');
    if (gzip) await expandGzip(archive, expanded);
    const images = await inspectDockerSave(gzip ? expanded : archive);
    if (gzip) await unlink(expanded);
    const assessment = await assess?.(images);
    const preview = {
      uploadId,
      checksum,
      sizeBytes,
      images,
      engineId: assessment?.engineId,
      expiresAt: Date.now() + previewLifetime,
      targetHash: context.targetHash,
    };
    await writeFile(join(dir, 'preview.json'), JSON.stringify({ ...context, preview }), {
      flag: 'wx',
      mode: 0o600,
    });
    scheduleSweep();
    return { ...preview, assessment };
  } catch (error) {
    if (dir) await removePreview(dir);
    throw error;
  } finally {
    active.delete(uploadId);
  }
}

async function ownedPreview(uploadId: string, userId: string, serverId: string) {
  const notFound = () => new NotFoundException('镜像预览不存在或已过期');
  if (!uuid.test(uploadId)) throw notFound();
  try {
    const dir = join(await previewRoot(false), uploadId);
    if (relative(dir, await realpath(dir)) !== '') throw notFound();
    const data: Context & { preview: ImageImportPreview } = JSON.parse(
      await readFile(join(dir, 'preview.json'), 'utf8'),
    );
    if (data.userId !== userId || data.serverId !== serverId) throw notFound();
    if (data.preview.expiresAt <= Date.now()) throw new GoneException('镜像预览已过期，请重新上传');
    return { dir, preview: data.preview };
  } catch (error) {
    if (absent(error)) throw notFound();
    throw error;
  }
}

export async function getStagedImageImport(uploadId: string, userId: string, serverId: string) {
  return (await ownedPreview(uploadId, userId, serverId)).preview;
}

export async function releaseStagedImageImport(uploadId: string, userId: string, serverId: string) {
  try {
    const { dir } = await ownedPreview(uploadId, userId, serverId);
    await removePreview(dir);
  } catch (error) {
    if (!(error instanceof NotFoundException || error instanceof GoneException)) throw error;
  }
}

export async function retainImageImport(
  uploadId: string,
  userId: string,
  serverId: string,
  taskId: string,
  logKey: string | null,
) {
  const { dir } = await ownedPreview(uploadId, userId, serverId);
  const destination = await taskImageFilePath(taskId, logKey, imageImportSuffix, true);
  try {
    await link(join(dir, 'archive'), destination);
  } catch (error) {
    if (absent(error)) throw new GoneException('镜像预览已过期，请重新上传');
    throw error;
  }
}

export async function imageImportTaskPath(taskId: string, logKey: string | null) {
  const path = await taskImageFilePath(taskId, logKey, imageImportSuffix, false);
  const info = await lstat(path).catch((error) => {
    if (!absent(error)) throw error;
  });
  if (!info?.isFile() || !info.size || info.isSymbolicLink())
    throw new NotFoundException('镜像任务归档不存在');
  return path;
}

export async function removeImageImport(taskId: string, logKey: string | null) {
  const path = await taskImageFilePath(taskId, logKey, imageImportSuffix, false);
  await unlink(path).catch((error) => {
    if (!absent(error)) throw error;
  });
}
