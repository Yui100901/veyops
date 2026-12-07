import { shellQuote as q } from '../pipelines/pipeline.validation';
import { validateExportDirectory } from './image-operation.dto';
import type { ImageImportPreview } from './offline-image-archive';

// Lock an owned directory instead of a mutable, user-selected lock file. Docker itself
// never receives a force option. A selected tag is checked again under this lock.
const engineLock = [
  'lock="$HOME/.veyops/artifacts"',
  '[[ "$(realpath -m -- "$lock")" == "$lock" ]]',
  'mkdir -p -- "$lock"',
  'exec 9<"$lock"',
  'flock -x 9',
].join('\n');

export function deleteImageCommand(reference: string, id: string) {
  return [
    engineLock,
    `[[ "$(docker image inspect --format '{{.Id}}' -- ${q(reference)})" == ${q(id)} ]] || { echo "所选镜像已变化" >&2; exit 1; }`,
    `containers=$(docker ps -aq --filter ${q('ancestor=' + id)})`,
    '[[ -z "$containers" ]] || { echo "有容器引用此镜像" >&2; exit 1; }',
    `docker image rm --no-prune -- ${q(id)}`,
  ].join('\n');
}

export function pullImageCommand(reference: string, dockerConfig: string) {
  const docker = 'docker --config ' + q(dockerConfig);
  return [
    engineLock,
    ...(!reference.includes('@')
      ? [
          `current=$(${docker} image inspect --format '{{.Id}}' -- ${q(reference)} 2>/dev/null || true)`,
          'if [[ -n "$current" ]]; then',
          `  containers=$(${docker} ps -aq --filter "ancestor=$current")`,
          '  [[ -z "$containers" ]] || { echo "目标标签对应镜像有容器使用，请按 Digest 拉取独立版本" >&2; exit 1; }',
          'fi',
        ]
      : []),
    `${docker} image pull --quiet -- ${q(reference)}`,
    `${docker} image inspect --format '{{.Id}}' -- ${q(reference)}`,
  ].join('\n');
}

export function loadImageCommand(
  archive: string,
  checksum: string,
  platform: string,
  id: string,
  tag?: string,
) {
  const inspect = "docker image inspect --format '{{.Id}}' -- ";
  return [
    engineLock,
    `[[ "$(docker version --format '{{.Server.Os}}/{{.Server.Arch}}')" == ${q(platform)} ]] || { echo "Docker 目标平台与来源镜像不一致" >&2; exit 1; }`,
    `archive=${q(archive)}`,
    'actual=$(sha256sum -- "$archive"); actual=${actual%% *}',
    `[[ "$actual" == ${q(checksum)} ]]`,
    ...(tag
      ? [
          `current=$(${inspect}${q(tag)} 2>/dev/null || true)`,
          `[[ -z "$current" || "$current" == ${q(id)} ]] || { echo "目标标签已用于其他镜像" >&2; exit 1; }`,
        ]
      : []),
    `if ! ${inspect}${q(id)} >/dev/null 2>&1; then`,
    // docker save by immutable image ID produces an untagged archive; reject tag-bearing
    // archives before loading so Docker cannot reassign additional tags implicitly.
    ' manifest=$(tar -xOzf "$archive" manifest.json)',
    ` if grep -Eq '"RepoTags"[[:space:]]*:[[:space:]]*\\[[[:space:]]*"' <<<"$manifest"; then echo "镜像归档包含未确认的标签" >&2; exit 1; fi`,
    ' docker image load --input "$archive" >/dev/null',
    'fi',
    `[[ "$(${inspect}${q(id)})" == ${q(id)} ]]`,
    ...(tag
      ? [
          `[[ -n "$current" ]] || docker image tag -- ${q(id)} ${q(tag)}`,
          `[[ "$(${inspect}${q(tag)})" == ${q(id)} ]]`,
        ]
      : []),
    `echo ${q('已验证目标镜像 ' + id)}`,
  ].join('\n');
}

export function imageArchiveName(id: string, reference: string) {
  const name =
    reference === id ? 'image' : reference.replace(/[^a-zA-Z0-9_.-]+/g, '-').slice(0, 88);
  return name + '-' + id.slice(7, 19) + '.tar.gz';
}

export const dockerPlatformCommand = [
  "engine=$(docker version --format '{{.Server.Os}}/{{.Server.Arch}}') || exit 1",
  'case "$engine" in',
  '  */arm)',
  "    machine=$(docker info --format '{{.Architecture}}') || exit 1",
  '    case "$machine" in',
  '      armv5*|armv6*|armv7*|armv8*) gen=${machine#armv}; engine="$engine/v${gen%%[!0-9]*}" ;;',
  '    esac ;;',
  'esac',
  'printf "%s\\n" "$engine"',
].join('\n');

/** arm64 implies the v8 baseline, amd64 implies v1. Other variants need observed evidence. */
export function importPlatformIssue(image: ImageImportPreview['images'][number], target: string) {
  const [os, architecture, variant] = target.split('/');
  const label = image.tags[0] ?? image.imageId;
  if (image.os !== os || image.architecture !== architecture)
    return `${label} 的平台为 ${image.platform}，目标平台为 ${target}。`;
  if (!image.variant || image.variant === variant) return;
  if (architecture === 'arm64' && ['v8', 'v8.0'].includes(image.variant)) return;
  if (architecture === 'amd64' && image.variant === 'v1') return;
  if (!variant)
    return `${label} 需要 ${image.platform}，目标仅能确认 ${target}，无法核对架构变体。`;
  return `${label} 需要 ${image.platform}，目标报告的架构变体为 ${target}。`;
}

export function importImageCommand(
  path: string,
  archive: Pick<ImageImportPreview, 'checksum' | 'images'>,
  platform: string,
) {
  const checks = archive.images.flatMap(({ imageId, tags }) =>
    [imageId, ...tags].map((reference) => 'check ' + q(imageId) + ' ' + q(reference)),
  );
  return [
    engineLock,
    `platform=${q(platform)}`,
    `os_arch=${q(platform.split('/').slice(0, 2).join('/'))}`,
    `[[ "$(${dockerPlatformCommand})" == "$platform" ]] || { echo 'Docker 目标平台已变化' >&2; exit 1; }`,
    `archive=${q(path)}`,
    'actual=$(sha256sum -- "$archive"); actual=${actual%% *}',
    `[[ "$actual" == ${q(archive.checksum)} ]] || { echo '镜像归档校验失败' >&2; exit 1; }`,
    'complete=true',
    'check() {',
    '  local current',
    '  if ! current=$(docker image inspect --format \'{{.Id}} {{.Os}}/{{.Architecture}}\' -- "$2" 2>/dev/null); then',
    '    complete=false; return 0',
    '  fi',
    '  [[ "$current" == "$1 $os_arch" ]] || { printf "目标镜像 %s 的身份或架构不一致\\n" "$2" >&2; return 1; }',
    '}',
    'check_all() {',
    ...checks.map((check) => '  ' + check),
    '}',
    'check_all',
    'if [[ "$complete" == false ]]; then',
    '  docker image load --input "$archive"',
    '  complete=true',
    '  check_all',
    '  [[ "$complete" == true ]] || { echo "导入后缺少预期镜像或标签" >&2; exit 1; }',
    'fi',
    'echo "目标镜像 ID、平台和标签均已验证。"',
  ].join('\n');
}

export function writeArchiveCommand(
  input: string,
  filename: string,
  archive: string,
  checksum: string,
) {
  const dir = validateExportDirectory(input);
  const path = dir === '~' || dir.startsWith('~/') ? '"$HOME"' + q(dir.slice(1)) : q(dir);
  return [
    'umask 077',
    `dir=${path}`,
    '[[ "$dir" = /* && "$(realpath -m -- "$dir")" == "$dir" ]] || { echo "导出目录不能经过符号链接" >&2; exit 1; }',
    'mkdir -p -- "$dir"',
    'cd -P -- "$dir"',
    '[[ "$PWD" == "$dir" ]]',
    `name=${q(filename)}`,
    '[[ ! -e "$name" && ! -L "$name" ]] || { echo "同名归档已存在" >&2; exit 1; }',
    'tmp=$(mktemp -- .veyops-export-XXXXXXXX)',
    'trap \'rm -f -- "$tmp"\' EXIT',
    `cat -- ${q(archive)} > "$tmp"`,
    'actual=$(sha256sum -- "$tmp"); actual=${actual%% *}',
    `[[ "$actual" == ${q(checksum)} ]]`,
    'ln -T -- "$tmp" "$name"',
    'printf "已保存镜像归档 %s/%s\\n" "$dir" "$name"',
  ].join('\n');
}
