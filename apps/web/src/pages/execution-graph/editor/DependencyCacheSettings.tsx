import { Field } from '../../../components';
import type { DependencyCache } from '../execution-graph-definition';

const example = {
  NPM: ['package-lock.json', 'node22-npm11', 'npm ci --prefer-offline'],
  MAVEN: ['deps.sha256', 'jdk21-maven3.9', 'mvn -C dependency:go-offline'],
  NUGET: ['packages.lock.json', 'dotnet10', 'dotnet restore --locked-mode'],
};
export function DependencyCacheSettings({
  value,
  canEdit,
  onChange,
}: {
  value?: DependencyCache;
  canEdit: boolean;
  onChange: (value?: DependencyCache) => void;
}) {
  const defaults = (tool: DependencyCache['tool']): DependencyCache => ({
    tool,
    lockFile: example[tool][0],
    toolchain: '',
    maxMiB: 64,
    expireDays: 7,
  });
  return (
    <fieldset
      className="graph-field-card"
      disabled={!canEdit}
      data-graph-node-field="dependencyCache"
    >
      <legend>依赖缓存</legend>
      <label className="checkbox-row">
        <input
          type="checkbox"
          checked={!!value}
          onChange={(e) => onChange(e.target.checked ? defaults('NPM') : undefined)}
        />
        在安装命令中使用经过校验的依赖包
      </label>
      {value && (
        <>
          <div className="form-grid">
            <Field label="依赖工具">
              <select
                value={value.tool}
                onChange={(e) => onChange(defaults(e.target.value as DependencyCache['tool']))}
              >
                <option value="NPM">npm</option>
                <option value="MAVEN">Maven</option>
                <option value="NUGET">NuGet</option>
              </select>
            </Field>
            <Field label="工具链版本标识">
              <input
                required
                maxLength={80}
                placeholder={example[value.tool][1]}
                value={value.toolchain}
                onChange={(e) => onChange({ ...value, toolchain: e.target.value })}
              />
            </Field>
          </div>
          <Field label="锁文件（相对构建目录）">
            <input
              value={value.lockFile}
              required
              maxLength={300}
              onChange={(e) => onChange({ ...value, lockFile: e.target.value })}
            />
          </Field>
          <div className="form-grid">
            <Field label="缓存容量上限（MiB）">
              <input
                required
                type="number"
                min={1}
                max={256}
                value={value.maxMiB || ''}
                onChange={(e) => onChange({ ...value, maxMiB: Number(e.target.value) })}
              />
            </Field>
            <Field label="缓存过期天数">
              <input
                required
                type="number"
                min={1}
                max={90}
                value={value.expireDays || ''}
                onChange={(e) => onChange({ ...value, expireDays: Number(e.target.value) })}
              />
            </Field>
          </div>
          <p className="field-note">
            执行机需有 Python 3。安装示例 · <code>{example[value.tool][2]}</code>。
            {value.tool === 'NPM'
              ? '安装期间自动设置 npm_config_cache。'
              : '请在安装脚本中按需使用 VEYOPS_DEPENDENCY_CACHE 临时目录，未设置时保留原安装方式。'}
            升级时同步修订工具链标识。注入机密的节点自动跳过缓存。
          </p>
        </>
      )}
    </fieldset>
  );
}
