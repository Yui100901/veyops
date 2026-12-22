import { DeleteIconButton, Field } from '../../../components';
import type { Repository } from '../../../models';
import type { SimplifiedSource } from '../simplified-flow';

export function SourceOptions({
  source,
  repositories,
  canEdit,
  onChange,
}: {
  source: SimplifiedSource;
  repositories: Repository[];
  canEdit: boolean;
  onChange: (patch: Partial<SimplifiedSource>) => void;
}) {
  const modules = source.submodules ?? [];
  const update = (values: typeof modules) =>
    onChange({ submodules: values.length ? values : undefined });
  const set = (index: number, patch: Partial<(typeof modules)[number]>) =>
    update(modules.map((m, i) => (i === index ? { ...m, ...patch } : m)));
  if (!source.repositoryId || (!canEdit && !modules.length && !source.lfs)) return null;
  const ssh = /^(ssh:\/\/|git@)/.test(
    repositories.find((r) => r.id === source.repositoryId)?.cloneUrl ?? '',
  );
  return (
    <details className="graph-field-card">
      <summary>
        子模块与大文件 · {modules.length ? `已绑定 ${modules.length} 个子模块` : '无子模块'}
        {source.lfs && ' · Git LFS'}
      </summary>
      <label className="checkbox-line">
        <input
          type="checkbox"
          checked={!!source.lfs}
          disabled={!canEdit || (ssh && !source.lfs)}
          onChange={(e) => onChange({ lfs: e.target.checked || undefined })}
        />
        下载并校验此仓库的 Git LFS 文件
      </label>
      <p className="field-note">
        {ssh
          ? '启用 LFS 需要项目仓库的 HTTPS 地址。'
          : '仅从本仓库 HTTPS 接口下载。每个源码项最多 128 个文件、合计 512 MiB。Linux 执行机需有 Python 3.8 以上版本。'}
      </p>
      <p className="field-note">
        仅拉取明确选择的一级子模块，使用主仓固定的提交。请先在项目中单独登记子仓和只读凭据，地址须与
        .gitmodules 完全一致。
      </p>
      {modules.map((m, index) => (
        <div
          className="graph-source-fields"
          key={index}
          data-graph-node-field={`start.sources.${source.id}.submodules.${index}.repositoryId`}
        >
          <Field label="子模块路径" required>
            <input
              value={m.path}
              maxLength={512}
              disabled={!canEdit}
              placeholder="libs/client"
              onChange={(e) => set(index, { path: e.target.value })}
            />
          </Field>
          <Field label="子仓库" required>
            <select
              disabled={!canEdit}
              value={m.repositoryId ?? ''}
              onChange={(e) => set(index, { repositoryId: e.target.value || undefined })}
            >
              <option value="">选择独立项目仓库</option>
              {repositories
                .filter((r) => r.id !== source.repositoryId)
                .map((r) => (
                  <option value={r.id} key={r.id}>
                    {r.name}
                  </option>
                ))}
            </select>
          </Field>
          {canEdit && (
            <DeleteIconButton
              label={`移除子模块 ${index + 1}`}
              onClick={() => update(modules.filter((_, i) => i !== index))}
            />
          )}
        </div>
      ))}
      {canEdit && modules.length < 8 && (
        <button
          type="button"
          className="button secondary small"
          onClick={() => update([...modules, { path: '' }])}
        >
          添加子模块
        </button>
      )}
    </details>
  );
}
