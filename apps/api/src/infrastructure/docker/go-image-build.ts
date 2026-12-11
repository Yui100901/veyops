import { spawn } from 'node:child_process';
import { isAbsolute } from 'node:path';
import { createInterface } from 'node:readline';
import { Readable } from 'node:stream';
import { pipeline } from 'node:stream/promises';
import type { ImageBuild } from './build-image';
import type { DockerEngine } from './engine';
import { inspectImage } from './images';
import { SecretRedactor } from '../ssh/secret-redactor';

export type BuildEndpoint = {
  socket: string;
  target?: { host: string; port: number; username: string; hostKeyFingerprint: string };
  credential?: Record<string, string>;
};

export async function buildWithGo(
  binary: string,
  engine: DockerEngine,
  start: () => Readable,
  build: ImageBuild,
) {
  if (!isAbsolute(binary) || !engine.buildEndpoint) throw Error('Go 构建程序或目标端点未配置');
  const { ID: engineID } = await engine.json<{ ID: string }>('/info');
  if (!engineID) throw Error('无法确认构建引擎身份');
  const { reference, dockerfile, registry, buildArgs } = build;
  const metadata = Buffer.from(
    JSON.stringify({
      engineID,
      endpoint: engine.buildEndpoint(),
      reference,
      dockerfile,
      registry,
      buildArgs,
    }),
  );
  if (metadata.length > 2 * 1024 * 1024) throw Error('构建参数过大');
  const length = Buffer.alloc(4);
  length.writeUInt32BE(metadata.length);
  const body = start();
  const child = spawn(binary, ['build-image'], {
    signal: engine.signal,
    windowsHide: true,
    stdio: ['pipe', 'pipe', 'pipe'],
  });
  const finished = new Promise<number | null>((resolve, reject) => {
    child.once('error', reject);
    child.once('close', resolve);
  });
  child.stderr.resume();
  const redactor = new SecretRedactor([...build.secrets, ...Object.values(buildArgs ?? {})]);
  async function readReceipt() {
    let builtId = '';
    for await (const line of createInterface({ input: child.stdout, crlfDelay: Infinity })) {
      const row = JSON.parse(line) as { id?: string; log?: string };
      if (row.log) build.log(redactor.write(row.log));
      if (row.id) builtId = row.id;
    }
    const tail = redactor.end();
    if (tail) build.log(tail);
    return builtId;
  }
  try {
    const send = pipeline(
      Readable.from(
        (async function* () {
          yield length;
          yield metadata;
          yield* body;
        })(),
      ),
      child.stdin,
      { signal: engine.signal },
    );
    const [code, id] = await Promise.all([finished, readReceipt(), send]);
    if (code !== 0 || !/^sha256:[a-f0-9]{64}$/.test(id)) throw Error('Go 构建未收到完整镜像回执');
    const image = await inspectImage(engine, reference);
    if (!image || image.Id !== id) throw Error('构建后的标签与镜像回执不同');
    return image;
  } finally {
    body.destroy();
    if (child.exitCode === null && child.signalCode === null) child.kill();
  }
}
