import { buildWithGo } from './go-image-build';
import { Readable } from 'node:stream';
import { DockerEngine } from './engine';
import { buildContext, type ContextFiles } from './build-context';
import { inspectImage } from './images';
import { SecretRedactor } from '../ssh/secret-redactor';

async function* progressLines(response: Readable) {
  let pending = '';
  const decoder = new TextDecoder();
  for await (const chunk of response) {
    const lines = (pending + decoder.decode(chunk, { stream: true })).split('\n');
    pending = lines.pop()!;
    if (pending.length > 1024 * 1024) throw Error('Docker 构建日志行过长');
    for (const line of lines) {
      if (line.length > 1024 * 1024) throw Error('Docker 构建日志行过长');
      yield line;
    }
  }
  yield pending + decoder.decode();
}
export interface ImageBuild {
  directory: string;
  dockerfile: string;
  reference: string;
  registry?: { address: string; username: string; password: string };
  log: (line: string) => void;
  secrets: string[];
  buildArgs?: Record<string, string>;
}
export async function buildDockerImage(
  engine: DockerEngine,
  files: ContextFiles,
  build: ImageBuild,
) {
  const context = await buildContext(files, build.directory, build.dockerfile, engine.signal);
  const image = await buildPreparedImage(engine, context, build);
  return { ...image, contextDigest: context.digest() };
}

export function checkBuildDockerfile(dockerfile: string) {
  // Engine's classic builder accepts a tar context and scoped registry config without a client session.
  if (
    /^\s*#\s*syntax\s*=|^\s*(?:RUN|ADD|COPY|FROM)\s+(?:[^\n]*\s)?--(?:mount|secret|ssh|link|platform|exclude|parents|checksum)(?:=|\s)|^\s*(?:RUN|COPY)\s+<</im.test(
      dockerfile,
    )
  )
    throw Error('Dockerfile 需要 BuildKit 专用功能，当前内置构建支持 Engine 经典构建器');
}

export async function buildPreparedImage(
  engine: DockerEngine,
  context: { dockerfile: string; start: () => Readable },
  build: ImageBuild,
) {
  checkBuildDockerfile(context.dockerfile);
  if (process.env.VEYOPS_BUILD_GO_BINARY)
    return buildWithGo(process.env.VEYOPS_BUILD_GO_BINARY, engine, () => context.start(), build);
  const auth = build.registry;
  const query = new URLSearchParams({
    dockerfile: build.dockerfile,
    t: build.reference,
    version: '1',
    rm: '1',
    forcerm: '1',
  });
  if (build.buildArgs && Object.keys(build.buildArgs).length)
    query.set('buildargs', JSON.stringify(build.buildArgs));
  const redactor = new SecretRedactor([...build.secrets, ...Object.values(build.buildArgs ?? {})]);
  const body = context.start();
  try {
    const response = await engine.stream('/build?' + query, 'POST', body, {
      'Content-Type': 'application/x-tar',
      ...(auth && {
        'X-Registry-Config': Buffer.from(
          JSON.stringify({
            [auth.address]: {
              username: auth.username,
              password: auth.password,
              serveraddress: auth.address,
            },
          }),
        ).toString('base64url'),
      }),
    });
    let builtId: string | undefined;
    try {
      for await (const line of progressLines(response)) {
        if (!line.trim()) continue;
        let row;
        try {
          row = JSON.parse(line);
        } catch {
          throw Error('Docker 构建日志流无效或已中断');
        }
        if (row.error || row.errorDetail)
          throw Error(
            redactor.write(String(row.errorDetail?.message || row.error || 'Docker 镜像构建失败')) +
              redactor.end(),
          );
        if (row.stream) build.log(redactor.write(String(row.stream)));
        if (row.aux?.ID) builtId = row.aux.ID;
      }
    } finally {
      response.destroy();
    }
    const tail = redactor.end();
    if (tail) build.log(tail);
    const image = await inspectImage(engine, build.reference);
    if (!builtId || !/^sha256:[0-9a-f]{64}$/.test(builtId) || image?.Id !== builtId)
      throw Error('构建未返回与本次标签一致的镜像 ID');
    return image;
  } finally {
    body.destroy();
  }
}
