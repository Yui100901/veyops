import { execFile } from 'node:child_process';
import { promisify } from 'node:util';
import { createHash } from 'node:crypto';
import { createReadStream } from 'node:fs';
import { lstat, readdir, readlink, realpath } from 'node:fs/promises';
import { dirname, isAbsolute, join, relative as relativeTo, resolve, sep } from 'node:path';
import type { Hash } from 'node:crypto';

export type PathArtifactKind = 'FILE' | 'DIRECTORY';
export type ArtifactDigest = { sha256: string; sizeBytes: number };

export class InvalidArtifactObject extends Error {}

function directoryEntry(hash: Hash, path: Buffer, file?: ArtifactDigest) {
  hash.update(file ? 'F\0' : 'D\0');
  hash.update(path);
  hash.update('\0');
  if (file) hash.update(file.sha256 + '\0' + file.sizeBytes + '\0');
}

async function fileDigest(path: string, signal?: AbortSignal): Promise<ArtifactDigest> {
  const hash = createHash('sha256');
  let sizeBytes = 0;
  for await (const chunk of createReadStream(path, { signal })) {
    sizeBytes += chunk.length;
    hash.update(chunk);
  }
  return { sha256: hash.digest('hex'), sizeBytes };
}

async function verifyWorkspaceLink(root: string, path: string, bytes: Buffer) {
  const target = new TextDecoder('utf-8', { fatal: true }).decode(bytes);
  if (isAbsolute(target)) throw new InvalidArtifactObject();
  let current = dirname(path);
  for (const part of target.split('/')) {
    current = await realpath(resolve(current, part)).catch(() => {
      throw new InvalidArtifactObject();
    });
    const destination = relativeTo(root, current);
    if (isAbsolute(destination) || destination === '..' || destination.startsWith('..' + sep))
      throw new InvalidArtifactObject();
  }
  await realpath(path).catch(() => {
    throw new InvalidArtifactObject();
  });
}

const exec = promisify(execFile);

export async function goDirectoryDigest(
  path: string,
  mode: 'strict' | 'export',
  excludes: readonly string[],
  signal?: AbortSignal,
): Promise<ArtifactDigest | undefined> {
  const binary = process.env.VEYOPS_WORKSPACE_GO_BINARY;
  if (!binary) return undefined;
  if (!isAbsolute(binary)) throw new Error('Go 工作区程序需要绝对路径');
  const { stdout } = await exec(binary, ['directory-digest', mode, path, ...excludes], {
    signal,
    windowsHide: true,
    maxBuffer: 16384,
  });
  const value = JSON.parse(stdout);
  if (
    !/^[a-f0-9]{64}$/.test(value.sha256) ||
    !Number.isSafeInteger(value.sizeBytes) ||
    value.sizeBytes < 0
  )
    throw new Error('工作区校验回执无效');
  return { sha256: value.sha256, sizeBytes: value.sizeBytes };
}

/** v1 manifest. Only full workspace snapshots accept validated relative symlinks. */
export async function artifactPathDigest(
  path: string,
  kind: PathArtifactKind,
  signal?: AbortSignal,
  filter?: (relativePath: string, name: string) => boolean,
  allowInternalSymlinks = false,
): Promise<ArtifactDigest> {
  const root = await lstat(path);
  if (kind === 'FILE' && root.isFile()) return fileDigest(path, signal);
  if (kind !== 'DIRECTORY' || !root.isDirectory()) throw new InvalidArtifactObject();
  if (!filter && !allowInternalSymlinks) {
    const result = await goDirectoryDigest(path, 'strict', [], signal);
    if (result) return result;
  }
  const canonicalRoot = allowInternalSymlinks ? await realpath(path) : undefined;
  const names: { relative: string; nameBytes: Buffer; kind: PathArtifactKind | 'LINK' }[] = [];
  const walk = async (directory: string, relativeDirectory: string) => {
    signal?.throwIfAborted();
    const entries = await readdir(directory, { encoding: 'buffer', withFileTypes: true });
    for (const entry of entries) {
      const name = new TextDecoder('utf-8', { fatal: true }).decode(entry.name);
      const relative = relativeDirectory ? relativeDirectory + '/' + name : name;
      if (filter && (!filter(relative, name) || (!entry.isDirectory() && !entry.isFile())))
        continue;
      const entryKind = entry.isFile()
        ? 'FILE'
        : entry.isDirectory()
          ? 'DIRECTORY'
          : allowInternalSymlinks && entry.isSymbolicLink()
            ? 'LINK'
            : undefined;
      if (!entryKind) throw new InvalidArtifactObject();
      names.push({ relative, nameBytes: Buffer.from('./' + relative), kind: entryKind });
      if (entry.isDirectory()) await walk(join(directory, name), relative);
    }
  };
  await walk(path, '');
  names.sort((left, right) => Buffer.compare(left.nameBytes, right.nameBytes));
  const hash = createHash('sha256');
  hash.update('veyops-directory-v1\0');
  let sizeBytes = 0;
  for (const entry of names) {
    const candidate = join(path, ...entry.relative.split('/'));
    const current = await lstat(candidate);
    if (entry.kind === 'LINK') {
      if (!current.isSymbolicLink() || !canonicalRoot) throw new InvalidArtifactObject();
      const target = await readlink(candidate, { encoding: 'buffer' });
      await verifyWorkspaceLink(canonicalRoot, candidate, target);
      hash.update('L\0');
      hash.update(entry.nameBytes);
      hash.update('\0');
      hash.update(target);
      hash.update('\0');
      continue;
    }
    if (entry.kind === 'FILE' ? !current.isFile() : !current.isDirectory())
      throw new InvalidArtifactObject();
    const digest = entry.kind === 'FILE' ? await fileDigest(candidate, signal) : undefined;
    directoryEntry(hash, entry.nameBytes, digest);
    sizeBytes += digest?.sizeBytes ?? 0;
    if (!Number.isSafeInteger(sizeBytes)) throw new InvalidArtifactObject();
  }
  return { sha256: hash.digest('hex'), sizeBytes };
}

/** The host only emits the final digest and size, never the full manifest. */
export const linuxArtifactDigest = String.raw`
export LC_ALL=C
checksum() {
  local result
  result=$(sha256sum < "$1") || return 1
  printf '%s' "$(cut -d' ' -f1 <<< "$result")"
}
validate_workspace_link() {
  local root="$1" path="$2" rest="$3" cursor part
  [[ "$rest" != /* ]] || return 45
  cursor="$root/${'${path%/*}'}"
  while true; do
    part="${'${rest%%/*}'}"
    IFS= read -r -d '' cursor < <(realpath -ez -- "$cursor/$part" 2>/dev/null) || return 45
    [[ "$cursor" == "$root" || "$cursor" == "$root/"* ]] || return 45
    [[ "$rest" == */* ]] || break
    rest="${'${rest#*/}'}"
  done
}
directory_manifest() (
  local directory="$1" allow_links="$2" name digest bytes link root
  cd -P -- "$directory" || exit 1
  root="$PWD"
  printf 'veyops-directory-v1\0'
  find . -mindepth 1 -print0 | sort -z | while IFS= read -r -d '' name; do
    if [[ -L "$name" ]]; then
      [[ "$allow_links" == yes ]] || exit 45
      IFS= read -r -d '' link < <(readlink -z -- "$name") || exit 45
      validate_workspace_link "$root" "$name" "$link" || exit 45
      printf 'L\0%s\0%s\0' "$name" "$link"
    elif [[ -d "$name" ]]; then
      printf 'D\0%s\0' "$name"
    elif [[ -f "$name" ]]; then
      digest=$(checksum "$name") || exit 1
      bytes=$(stat -c '%s' -- "$name") || exit 1
      printf 'F\0%s\0%s\0%s\0' "$name" "$digest" "$bytes"
    else
      exit 45
    fi
  done
)
artifact_digest() {
  local kind="$1" path="$2" allow_links="${'${3:-no}'}" digest bytes
  if [[ -L "$path" ]]; then return 45; fi
  if [[ "$kind" == FILE ]]; then
    [[ -f "$path" ]] || return 45
    digest=$(checksum "$path") || return 1
    bytes=$(stat -c '%s' -- "$path") || return 1
  else
    [[ -d "$path" ]] || return 45
    digest=$(directory_manifest "$path" "$allow_links" | sha256sum | cut -d' ' -f1) || return $?
    bytes=$(find "$path" -type f -printf '%s\n' | awk '{n += $1} END {printf "%.0f", n}') || return 1
  fi
  printf '%s:%s' "$digest" "$bytes"
}
`;
