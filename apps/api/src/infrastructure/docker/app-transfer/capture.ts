import { createReadStream, createWriteStream } from 'node:fs';
import { join } from 'node:path';
import { goVolumeCopy } from './go-volume';
import { DockerEngine } from '../engine';
import { saveImageArchive } from '../images';
import { capturePlan, volumeUse } from './source';
import { DockerResources } from '../resources';
import type { RecreationInspect } from '../recreation-plan';
import { listContainers } from '../containers';
import {
  check,
  hash,
  maxFile,
  maxPackage,
  failureStatus,
  type CaptureInput,
  type Journal,
} from './types';
import { volumeAccess, getVolume, treeReceipt, saveStream } from './volume';

export async function captureApp(
  e: DockerEngine,
  input: CaptureInput,
  owner: string,
  directory: string,
  fingerprint: string,
  log: Journal,
) {
  const plan = await capturePlan(e, input);
  check(
    !plan.blocks.length && plan.fingerprint === fingerprint,
    '源容器、写入方或构建配置发生变化，请重新预检。' + plan.blocks.join('；'),
  );
  const m = plan.manifest;
  let total = 0;
  for (const [i, image] of m.images.entries()) {
    if (input.offline) {
      const file = 'image-' + i + '.tgz';
      const r = await saveImageArchive(
        e,
        image.id,
        () => createWriteStream(join(directory, file), { mode: 0o600, flags: 'wx' }),
        Math.min(maxFile, maxPackage - total),
      );
      image.archive = { file, bytes: r.sizeBytes, sha256: r.checksum };
      total += r.sizeBytes;
    }
    await log('image', image.id, input.offline ? 'EXPORTED' : 'REFERENCE');
  }
  for (const [i, v] of m.volumes.entries()) {
    if (!input.volumes.includes(v.name)) {
      await log('volume', v.name, 'NOT_COPIED');
      continue;
    }
    const file = 'volume-' + i + '.tar';
    await log('volume', v.name, 'COPYING');
    try {
      const writers = async () => {
        const rows = volumeUse(await listContainers(e), v.name);
        check(
          rows.every((r) => ['exited', 'created', 'dead'].includes(r.state)),
          '源卷出现活跃写入方：' + v.name,
        );
        const states = [];
        for (const row of rows) {
          const r = await new DockerResources(e).container<RecreationInspect>(row.id);
          check(!r.State.Running, '卷有活跃写入方');
          states.push([row.id, r.RestartCount, r.State.StartedAt, r.State.FinishedAt]);
        }
        return hash(states);
      };
      const before = await writers();
      await volumeAccess(
        e,
        v.name,
        m.containers.find((c) => c.mounts.some((x) => x.source === v.name))!.image,
        false,
        'helper-' + owner,
        async (id, path) => {
          const output = join(directory, file);
          const limit = Math.min(maxFile, maxPackage - total);
          const binary = process.env.VEYOPS_APP_TRANSFER_GO_BINARY;
          const r = binary
            ? await goVolumeCopy(binary, e, {
                operation: 'capture',
                engineID: m.engine,
                owner,
                volume: v.name,
                helper: id,
                path,
                file: output,
                limit,
              })
            : await saveStream(await getVolume(e, id, path), output, limit, e.signal);
          const tree = await treeReceipt(createReadStream(join(directory, file)), e.signal);
          const after = await treeReceipt(await getVolume(e, id, path), e.signal);
          check(
            hash(tree) === hash(after) && (await writers()) === before,
            '两次读取的卷内容或写入方不同',
          );
          v.archive = { file, ...r };
          v.tree = tree;
          total += r.bytes;
        },
      );
    } catch (err) {
      await log('volume', v.name, failureStatus(err));
      throw err;
    }
    await log(
      'volume',
      v.name,
      v.tree!.files || v.tree!.directories > 0 ? 'VERIFIED' : 'EMPTY',
      v.tree!.files + ' 文件 · ' + v.tree!.bytes + ' 字节 · ' + v.tree!.digest,
    );
  }
  const after = await capturePlan(e, input);
  check(!after.blocks.length && after.fingerprint === fingerprint, '备份期间源状态发生变化');
  m.created = Date.now();
  return m;
}
