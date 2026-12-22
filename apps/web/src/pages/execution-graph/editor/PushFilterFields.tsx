import { useState } from 'react';
import { Field } from '../../../components';
import type { PushFilter } from './graph-trigger-model';

const fields = [
  ['branches', '允许分支', 'main\nrelease/*'],
  ['excludeBranches', '排除分支', 'release/experimental'],
  ['paths', '包含路径', 'api/**\nshared/schema.json'],
  ['excludePaths', '排除路径', 'api/docs/**'],
] as const;

function lines(text: string) {
  return text
    .split('\n')
    .map((line) => line.trim())
    .filter(Boolean);
}

function matches(list: string[] | undefined, name: string, suffix: string) {
  return list?.some((entry) =>
    entry.endsWith(suffix) ? name.startsWith(entry.slice(0, -suffix.length) + '/') : name === entry,
  );
}

function preview(filter: PushFilter, branch: string, fixed: string, paths: string[]) {
  if (!branch) return '请输入模拟分支。';
  if (matches(filter.excludeBranches, branch, '/*')) return '忽略 · 分支命中排除条件';
  if (filter.branches ? !matches(filter.branches, branch, '/*') : fixed && fixed !== branch)
    return '忽略 · 分支不在允许范围';
  if (!filter.branches && !fixed)
    return '分支使用仓库默认值，请先在开始节点明确分支或填写允许分支再模拟。';
  if (!filter.paths && !filter.excludePaths) return '命中 · 分支符合条件';
  if (!paths.length) return '忽略 · 没有变更文件';
  const count = paths.filter(
    (path) =>
      !matches(filter.excludePaths, path, '/**') &&
      (!filter.paths || matches(filter.paths, path, '/**')),
  ).length;
  return count ? '命中 · 有 ' + count + ' 个路径符合条件' : '忽略 · 无匹配路径或均被排除';
}

export function PushFilterFields({
  value,
  onChange,
  fixed,
}: {
  value: PushFilter;
  onChange: (filter: PushFilter) => void;
  fixed: string;
}) {
  const [branch, setBranch] = useState(
    value.branches?.find((name) => !name.endsWith('/*')) ?? fixed,
  );
  const [paths, setPaths] = useState('');
  return (
    <fieldset className="graph-push-filter">
      <legend>分支和路径</legend>
      <p className="field-note">
        每行一项，区分大小写。允许分支留空时沿用开始节点。填写后仅授权所列分支，分支前缀用
        /*，目录用 /**。排除优先，至少一个文件命中才会运行。
      </p>
      {fields.map(([key, title, example]) => (
        <Field key={key} label={title}>
          <textarea
            aria-label={title}
            rows={2}
            maxLength={8192}
            defaultValue={value[key]?.join('\n') ?? ''}
            placeholder={example}
            onChange={(event) => {
              const entries = lines(event.target.value);
              const next = { ...value };
              if (entries.length) next[key] = entries;
              else delete next[key];
              onChange(next);
            }}
          />
        </Field>
      ))}
      {value.branches && (
        <p className="field-note">只允许受信任的分支。多分支规则不能使用自动构建凭据授权。</p>
      )}
      <details>
        <summary>模拟推送匹配</summary>
        <Field label="模拟分支">
          <input value={branch} onChange={(e) => setBranch(e.target.value)} maxLength={255} />
        </Field>
        <Field label="模拟变更文件" hint="每行一个相对路径。重命名请同时填写新旧路径。">
          <textarea
            rows={3}
            maxLength={16384}
            value={paths}
            onChange={(e) => setPaths(e.target.value)}
          />
        </Field>
        <p role="status">{preview(value, branch.trim(), fixed, lines(paths))}</p>
        <p className="field-note">
          仅模拟匹配，不访问仓库。正式推送会核实分支、提交和变更范围。强推或无法核实的范围请查看事件并人工复核。
        </p>
      </details>
    </fieldset>
  );
}
