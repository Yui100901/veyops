import { DeleteIconButton, ErrorBanner, Field } from '../../components';
import type { EnvironmentSetSummary } from '../projects/environments/ProjectEnvironmentSets';
import {
  useEnvironmentSetVariables,
  type EnvironmentSet,
} from '../projects/environments/useEnvironmentSetVariables';

export type BuildArg = { name: string; environmentSetId: string; key: string };
export type RecordedBuildArg = BuildArg & { revision: number };
export type BuildArgChange = { name: string; kind: 'ADDED' | 'CHANGED' | 'REMOVED' };

export function BuildArgList({
  args,
  sets,
}: {
  args: RecordedBuildArg[];
  sets: EnvironmentSetSummary[];
}) {
  return args.map((arg) => (
    <span key={arg.name}>
      <code>{arg.name}</code> ←{' '}
      {sets.find((set) => set.id === arg.environmentSetId)?.name ?? arg.environmentSetId}
      {' / '}
      <code>{arg.key}</code> · 修订 {arg.revision}
    </span>
  ));
}

function VariablePicker({
  arg,
  update,
  snapshot,
  missing,
}: {
  arg: BuildArg;
  update: (change: Partial<BuildArg>) => void;
  snapshot?: EnvironmentSet;
  missing: boolean;
}) {
  const keys =
    snapshot?.variables.filter(
      (variable) => !variable.isSecret && variable.secretSource !== 'CREDENTIAL',
    ) ?? [];
  const unavailable = arg.key && !keys.some((variable) => variable.key === arg.key);
  return (
    <div>
      <Field label="来源变量">
        <select
          required
          aria-label="来源变量"
          value={arg.key}
          disabled={!arg.environmentSetId}
          onChange={(e) =>
            update({ key: e.target.value, ...(arg.name ? {} : { name: e.target.value }) })
          }
        >
          <option value="">选择普通变量</option>
          {unavailable && (
            <option disabled value={arg.key}>
              {arg.key}
              {snapshot ? '（不可用）' : ''}
            </option>
          )}
          {keys.map((variable) => (
            <option key={variable.key}>{variable.key}</option>
          ))}
        </select>
      </Field>
      {snapshot && !keys.length && <p className="field-note">该集合没有普通变量。</p>}
      {missing && <p className="field-note">无法读取该变量集合，请重新选择来源。</p>}
    </div>
  );
}

export function BuildArgEditor({
  projectId,
  args,
  sets,
  setsError,
  change,
}: {
  projectId: string;
  args: BuildArg[];
  sets: EnvironmentSetSummary[];
  setsError: string;
  change: (args: BuildArg[]) => void;
}) {
  const selectedIds = [...new Set(args.map((arg) => arg.environmentSetId).filter(Boolean))]
    .sort()
    .join(',');
  const snapshots = useEnvironmentSetVariables(
    '/projects/' + encodeURIComponent(projectId),
    selectedIds,
  );
  return (
    <section aria-label="外部构建参数" className="image-build-args">
      <div className="heading-actions">
        <strong>外部构建参数</strong>
        <button
          type="button"
          className="button secondary small"
          disabled={args.length >= 32}
          onClick={() => change([...args, { name: '', environmentSetId: '', key: '' }])}
        >
          添加参数
        </button>
      </div>
      {!args.length && <p className="field-note">当前使用 Dockerfile 中的默认值。</p>}
      {args.map((arg, index) => {
        const update = (delta: Partial<BuildArg>) =>
          change(args.map((item, i) => (i === index ? { ...item, ...delta } : item)));
        return (
          <div
            key={index}
            className="image-build-arg-row"
            role="group"
            aria-label={'构建参数 ' + (index + 1)}
          >
            <Field label="Dockerfile ARG 名称">
              <input
                required
                spellCheck={false}
                value={arg.name}
                onChange={(e) => update({ name: e.target.value })}
              />
            </Field>
            <Field label="来源变量集合">
              <select
                required
                aria-label="来源变量集合"
                value={arg.environmentSetId}
                onChange={(e) => update({ environmentSetId: e.target.value, key: '' })}
              >
                <option value="">选择集合</option>
                {arg.environmentSetId && !sets.some((s) => s.id === arg.environmentSetId) && (
                  <option disabled value={arg.environmentSetId}>
                    {arg.environmentSetId}
                  </option>
                )}
                {sets.map((set) => (
                  <option key={set.id} value={set.id}>
                    {set.name}
                  </option>
                ))}
              </select>
            </Field>
            <VariablePicker
              arg={arg}
              update={update}
              snapshot={snapshots?.get(arg.environmentSetId)}
              missing={Boolean(
                arg.environmentSetId && snapshots && !snapshots.get(arg.environmentSetId),
              )}
            />
            <DeleteIconButton
              label={'移除参数 ' + (arg.name || index + 1)}
              onClick={() => change(args.filter((_, i) => i !== index))}
            />
          </div>
        );
      })}
      {args.length > 0 && <ErrorBanner error={setsError} />}
    </section>
  );
}
