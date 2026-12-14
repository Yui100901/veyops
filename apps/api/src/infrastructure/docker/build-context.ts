import { createHash } from 'node:crypto';
import { Transform } from 'node:stream';
import { createReadStream, constants } from 'node:fs';
import { lstat, readdir, readlink, realpath } from 'node:fs/promises';
import nativePath, { posix } from 'node:path';
import type { Readable } from 'node:stream';
import { pipeline } from 'node:stream/promises';
import { promisify } from 'node:util';
import type { SFTPWrapper } from 'ssh2';
import { pack } from 'tar-stream';
import picomatch from 'picomatch';
import { readBytes } from './engine';

interface EntryStat {
  size: number;
  mode: number;
  isFile(): boolean;
  isSymbolicLink(): boolean;
  isDirectory(): boolean;
}
export interface ContextFiles {
  // Only paths on the source filesystem vary. Dockerfile, ignore and tar names are always POSIX.
  paths: Pick<typeof posix, 'isAbsolute' | 'join'>;
  list(path: string): Promise<string[]>;
  stat(path: string): Promise<EntryStat>;
  real(path: string): Promise<string>;
  link(path: string): Promise<string>;
  open(path: string): Readable;
}
export const localContextFiles: ContextFiles = {
  paths: nativePath,
  list: readdir,
  stat: lstat,
  real: realpath,
  link: readlink,
  open: (path) =>
    createReadStream(path, {
      flags: (constants.O_RDONLY | constants.O_NOFOLLOW) as unknown as string,
    }),
};
export function remoteContextFiles(sftp: SFTPWrapper): ContextFiles {
  return {
    paths: posix,
    list: async (path) =>
      (await promisify(sftp.readdir.bind(sftp))(path)).map((entry) => entry.filename),
    stat: promisify(sftp.lstat.bind(sftp)),
    real: promisify(sftp.realpath.bind(sftp)),
    link: promisify(sftp.readlink.bind(sftp)),
    open: (path) => sftp.createReadStream(path),
  };
}

function rules(text: string) {
  return text
    .replace(/^\uFEFF/, '')
    .split(/\r?\n/)
    .flatMap((raw) => {
      if (raw.startsWith('#') || !raw.trim()) return [];
      let pattern = raw.trim();
      const include = pattern.startsWith('!');
      if (include) pattern = pattern.slice(1).trim();
      pattern = posix.normalize(pattern).replace(/^\/+|\/+$/g, '');
      if (pattern === '.') return [];
      return [
        {
          include,
          matches: picomatch(pattern, {
            dot: true,
            nonegate: true,
            noext: true,
            nobrace: true,
            posix: true,
          }),
        },
      ];
    });
}

export async function buildContext(
  fs: ContextFiles,
  root: string,
  file: string,
  signal: AbortSignal,
  stableTime = false,
  visit?: (path: string) => void,
) {
  if (
    !fs.paths.isAbsolute(root) ||
    (await fs.real(root)) !== root ||
    !file ||
    file.includes('\\') ||
    /^[a-z]:/i.test(file) ||
    posix.isAbsolute(file) ||
    posix.normalize(file) !== file ||
    file === '..' ||
    file.startsWith('../')
  )
    throw Error('Docker 构建路径超出工作区');
  async function control(name: string, optional = false) {
    const path = fs.paths.join(root, name);
    let info: EntryStat;
    try {
      info = await fs.stat(path);
    } catch (error) {
      if (optional && ['ENOENT', 2].includes((error as { code: string | number }).code)) return;
      throw error;
    }
    if (!info.isFile() || (await fs.real(path)) !== path)
      throw Error('Docker 构建控制文件须为工作区中的普通文件');
    return await readBytes(fs.open(path), 2 * 1024 * 1024);
  }
  const dockerfile = (await control(file))!;
  const specific = file + '.dockerignore';
  const specificRules = await control(specific, true);
  const ignoreName = specificRules === undefined ? '.dockerignore' : specific;
  const ignore = specificRules ?? (await control('.dockerignore', true));
  const controls = new Map<string, Buffer>([[file, dockerfile]]);
  if (ignore) controls.set(ignoreName, ignore);
  const patterns = rules(ignore?.toString('utf8') ?? '');
  const output = pack();
  const manifest = createHash('sha256');
  let fingerprint: string | undefined;
  const record = (path: string, mode: number, kind: string, value: string) => {
    // Git metadata changes even between two checkouts of one commit. The source fingerprint
    // describes the application tree. A prepared rebuild also verifies the exact tar bytes.
    if (!path.split('/').includes('.git'))
      manifest.update(JSON.stringify([path, mode & 0o777, kind, value]) + '\n');
  };
  const produce = async (directory: string) => {
    signal.throwIfAborted();
    const base = fs.paths.join(root, directory);
    if ((await fs.real(base)) !== base) throw Error('Docker 构建目录在读取期间发生变化');
    for (const leaf of (await fs.list(base)).sort()) {
      signal.throwIfAborted();
      if (!leaf || leaf === '.' || leaf === '..' || leaf.includes('/') || leaf.includes('\0'))
        throw Error('无效的构建文件名');
      const name = posix.join(directory, leaf);
      const path = fs.paths.join(root, name);
      const stat = await fs.stat(path);
      const components = name.split('/');
      const parents = components.map((_, i) => components.slice(0, i + 1).join('/'));
      let include = true;
      for (const rule of patterns)
        if (parents.some((parent) => rule.matches(parent))) include = rule.include;
      const directoryEntry = stat.isDirectory();
      if (include || name === file || name === ignoreName) {
        visit?.(name);
        const hdr = {
          name,
          ...(stableTime && { mtime: new Date(0) }),
          mode: stat.mode & 0o7777,
          size: stat.size,
        };
        const checkedControl = controls.get(name);
        if (checkedControl) {
          if (!stat.isFile()) throw Error('构建控制文件在读取期间发生变化');
          record(
            name,
            stat.mode,
            'file',
            createHash('sha256').update(checkedControl).digest('hex'),
          );
          output.entry({ ...hdr, size: checkedControl.length }, checkedControl);
        } else if (stat.isFile()) {
          if ((await fs.real(path)) !== path) throw Error('构建文件在读取期间发生变化');
          const hash = createHash('sha256');
          const observe = new Transform({
            transform(chunk, _encoding, done) {
              hash.update(chunk);
              done(null, chunk);
            },
          });
          await pipeline(fs.open(path), observe, output.entry(hdr), { signal });
          record(name, stat.mode, 'file', hash.digest('hex'));
        } else if (directoryEntry || stat.isSymbolicLink()) {
          const linkname = directoryEntry ? '' : await fs.link(path);
          record(name, stat.mode, directoryEntry ? 'directory' : 'symlink', linkname);
          output.entry(
            {
              ...hdr,
              size: 0,
              type: directoryEntry ? 'directory' : 'symlink',
              ...(!directoryEntry && { linkname }),
            },
            Buffer.alloc(0),
          );
        } else throw Error('构建上下文包含不支持的特殊文件');
      }
      if (
        directoryEntry &&
        (include || patterns.some((rule) => rule.include) || file.startsWith(name + '/'))
      )
        await produce(name);
    }
  };
  const start = () => {
    void produce('').then(
      () => {
        fingerprint = manifest.digest('hex');
        output.finalize();
      },
      (error) => output.destroy(error),
    );
    return output;
  };
  return {
    dockerfile: dockerfile.toString('utf8'),
    start,
    digest: () => {
      if (!fingerprint) throw Error('Docker 上下文传输未完成');
      return fingerprint;
    },
  };
}
