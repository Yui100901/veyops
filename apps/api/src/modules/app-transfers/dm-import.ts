import { spawn } from 'node:child_process';
import { readFile } from 'node:fs/promises';
import { join, isAbsolute } from 'node:path';
import type { Readable } from 'node:stream';
import { pipeline } from 'node:stream/promises';
import { check, hash, type Manifest } from '../../infrastructure/docker/app-transfer/types';
import { project } from '../../infrastructure/docker/app-transfer/source';
import type { RecreationInspect } from '../../infrastructure/docker/recreation-plan';

type Material = {
  containers: RecreationInspect[];
  images: Manifest['images'];
  networks: Record<string, { driver: string; internal: boolean }>;
  volumes: Record<string, string>;
};

export async function importDMMaterial(
  binary: string,
  dir: string,
  source: Readable,
  contentType: string,
  signal: AbortSignal,
): Promise<Manifest> {
  check(isAbsolute(binary), '请配置同版本 Go 卷传输程序的绝对路径');
  const child = spawn(binary, ['import-dm-media', contentType], {
    cwd: dir,
    env: { ...process.env, TMPDIR: dir, TEMP: dir, TMP: dir },
    signal,
    windowsHide: true,
    stdio: ['pipe', 'ignore', 'ignore'],
  });
  const closed = new Promise<number | null>((resolve, reject) => {
    child.once('error', reject);
    child.once('close', resolve);
  });
  try {
    const [code] = await Promise.all([closed, pipeline(source, child.stdin, { signal })]);
    check(
      code === 0,
      'dm 包无法登记，请核对校验、签名、口令、空间，以及每个容器是否有支持的内嵌 Linux 镜像和本地网络、卷',
    );
  } finally {
    if (child.exitCode === null && child.signalCode === null) child.kill();
    await closed.catch(() => undefined);
  }
  const m: Material = JSON.parse(await readFile(join(dir, 'dm-input.json'), 'utf8'));
  const containers = m.containers.map((c) => project({ ...c, Mounts: c.Mounts ?? [] }));
  const volumes = Object.entries(m.volumes).map(([name, driver]) => ({
    name,
    driver,
    copyable: containers.some((c) => c.mounts.some((v) => v.kind === 'named' && v.source === name)),
    writers: [],
  }));
  const networks = [...new Set(containers.flatMap((c) => c.networks.map((n) => n.name)))].map(
    (name) => {
      const net = Object.hasOwn(m.networks, name)
        ? m.networks[name]
        : name === 'bridge'
          ? { driver: 'bridge', internal: false }
          : name === 'none'
            ? { driver: 'null', internal: false }
            : undefined;
      check(net, 'dm 包缺少自定义网络元数据');
      return { name, ...net };
    },
  );
  return {
    version: 1,
    created: Date.now(),
    engine: 'dm-v1:' + hash(containers.map((c) => c.id)),
    containers,
    volumes,
    networks,
    images: m.images,
  };
}
