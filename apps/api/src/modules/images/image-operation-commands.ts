import { shellQuote as q } from '../pipelines/pipeline.validation';
import { validateExportDirectory } from './image-operation.dto';
import type { ImageImportPreview } from './offline-image-archive';

export function imageArchiveName(id: string, reference: string) {
  const name =
    reference === id ? 'image' : reference.replace(/[^a-zA-Z0-9_.-]+/g, '-').slice(0, 88);
  return name + '-' + id.slice(7, 19) + '.tar.gz';
}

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
