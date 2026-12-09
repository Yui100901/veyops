import { createHash } from 'node:crypto';
import { createReadStream, createWriteStream } from 'node:fs';
import { rm } from 'node:fs/promises';
import { createGzip } from 'node:zlib';
import { pipeline } from 'node:stream/promises';
import { DockerEngine } from '../../infrastructure/docker/engine';
import { DockerResources } from '../../infrastructure/docker/resources';
import { inspectImage, inspectedPlatform } from '../../infrastructure/docker/images';
import { hash } from '../../infrastructure/docker/app-transfer/types';
import { meter, saveStream } from '../../infrastructure/docker/app-transfer/volume';
import { inspectDockerSave, maxExpandedArchiveBytes } from '../images/docker-save-archive';
import { IMAGE_IMPORT_MAX_BYTES } from '../images/offline-image-archive';
import { imageReference } from '../images/image-operation.dto';
export async function setPlan(e: DockerEngine, refs: string[]) {
  const engine = (await new DockerResources(e).info()).ID;
  if (!engine) throw Error('引擎身份未知');
  const images = [];
  for (const ref of [...new Set(refs)]) {
    const reference = imageReference(ref);
    if (!reference.tag || reference.digest) throw Error('镜像集需要带明确标签的镜像名称');
    const i = await inspectImage(e, ref);
    if (!i) throw Error('找不到镜像 ' + ref);
    images.push({
      reference: ref,
      id: i.Id,
      platform: inspectedPlatform(i),
      sources: (i.RepoDigests ?? []).slice().sort(),
    });
  }
  return { engine, images };
}
export async function exportSet(
  e: DockerEngine,
  p: Awaited<ReturnType<typeof setPlan>>,
  file: string,
) {
  const refs = p.images.map((i) => i.reference);
  if (hash(await setPlan(e, refs)) !== hash(p)) throw Error('导出前镜像引用或引擎已变化');
  const raw = file + '.tar';
  try {
    await saveStream(
      await new DockerResources(e).archiveImages(refs),
      raw,
      maxExpandedArchiveBytes,
      e.signal,
    );
    const actual = await inspectDockerSave(raw);
    const selectedTags = new Set(refs.map((ref) => imageReference(ref).canonical));
    if (
      actual.some((a) => a.tags.some((tag) => !selectedTags.has(imageReference(tag).canonical))) ||
      actual.length !== new Set(p.images.map((i) => i.id)).size ||
      p.images.some(
        (w) =>
          !actual.some(
            (a) =>
              a.imageId === w.id &&
              a.platform === w.platform &&
              a.tags.some(
                (t) => imageReference(t).canonical === imageReference(w.reference).canonical,
              ),
          ),
      )
    )
      throw Error('离线镜像集的镜像、标签或平台未通过验证');
    const digest = createHash('sha256');
    let bytes = 0;
    await pipeline(
      createReadStream(raw),
      createGzip({ level: 1 }),
      meter(IMAGE_IMPORT_MAX_BYTES, (b) => {
        bytes += b.length;
        digest.update(b);
      }),
      createWriteStream(file, { flags: 'w', mode: 0o600 }),
      { signal: e.signal },
    );
    return { bytes, sha256: digest.digest('hex') };
  } finally {
    await rm(raw, { force: true });
  }
}
