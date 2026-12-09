import { createHash } from 'node:crypto';
import { createReadStream, createWriteStream } from 'node:fs';
import { Transform } from 'node:stream';
import { posix } from 'node:path';
import { pipeline } from 'node:stream/promises';
import { buildContext, localContextFiles } from './build-context';
import { checkBuildDockerfile } from './build-image';

// Only literal local paths can be checked without interpreting Dockerfile variables or stages.
function literalCopySources(text: string) {
  const required = new Set<string>();
  for (const line of text.replace(/\\\r?\n/g, ' ').split(/\r?\n/)) {
    const instruction = /^\s*(?:COPY|ADD)\s+(.+)$/i.exec(line);
    if (!instruction) continue;
    const args = instruction[1].trim().replace(/^(?:(?:--chown|--chmod)=\S+\s+)*/i, '');
    if (args.startsWith('--')) continue;
    let tokens: unknown;
    if (args.startsWith('[')) {
      try {
        tokens = JSON.parse(args);
      } catch {
        continue;
      }
    } else if (/^[\w./@+% :\t-]+$/.test(args)) tokens = args.split(/\s+/);
    if (!Array.isArray(tokens)) continue;
    for (const source of tokens.slice(0, -1)) {
      if (typeof source !== 'string' || !source || /[\\$*?[\]:]/.test(source)) continue;
      const path = posix.normalize(source).replace(/^\/+|\/+$/g, '');
      if (path && path !== '.' && !path.startsWith('..')) required.add(path);
    }
  }
  return required;
}
// Preview and execution consume independent private copies. Bind the exact request body to the preview.
export async function prepareBuild(
  directory: string,
  file: string,
  archive: string,
  signal: AbortSignal,
) {
  const ctx = await buildContext(localContextFiles, directory, file, signal, true, (path) => {
    if (!missing.size) return;
    for (let name = path; name !== '.'; name = posix.dirname(name)) missing.delete(name);
  });
  const missing = literalCopySources(ctx.dockerfile);
  checkBuildDockerfile(ctx.dockerfile);
  const hash = createHash('sha256');
  let bytes = 0;
  const inspect = new Transform({
    transform(chunk: Buffer, _encoding, done) {
      bytes += chunk.length;
      if (bytes > 1024 ** 3)
        return done(Error('重建上下文超过 1 GiB，请通过 .dockerignore 收窄范围'));
      hash.update(chunk);
      done(null, chunk);
    },
  });
  await pipeline(ctx.start(), inspect, createWriteStream(archive, { flags: 'wx', mode: 0o600 }), {
    signal,
  });
  if (missing.size)
    throw Error('构建上下文缺少 Dockerfile 引用的路径：' + [...missing].slice(0, 5).join('、'));
  return {
    dockerfile: ctx.dockerfile,
    start: () => createReadStream(archive),
    tarDigest: hash.digest('hex'),
    sourceDigest: ctx.digest(),
    bytes,
  };
}
