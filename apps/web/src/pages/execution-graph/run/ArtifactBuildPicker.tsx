import { useState } from 'react';
import { api, formatTime, message } from '../../../api';
import { ErrorBanner, Field } from '../../../components';
import { useProjectArtifactDefinitions } from '../../projects/delivery/ArtifactDefinitionPicker';
import { ChoicePageControls, useChoicePage } from './ArtifactChoicePage';

type Build = { id: string; name: string; createdAt: number };
type Binding = { fieldId: string; definitionId: string };

export function ArtifactBuildPicker({
  projectId,
  serviceId,
  bindings,
  values,
  fill,
}: {
  projectId: string;
  serviceId?: string;
  bindings: Binding[];
  values: Record<string, unknown>;
  fill: (versions: Record<string, string | undefined>) => void;
}) {
  const definitions = useProjectArtifactDefinitions(projectId, true);
  const query = new URLSearchParams({
    projectId,
    definitions: [...new Set(bindings.map((b) => b.definitionId))].join(','),
  });
  if (serviceId) query.set('serviceId', serviceId);
  const builds = useChoicePage<Build>('/artifacts/builds', query);
  const [selected, setSelected] = useState<Build>();
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  const [unresolved, setUnresolved] = useState<{ fieldId: string; reason: string }[]>([]);
  const options = new Map((builds.data?.items ?? []).map((r) => [r.id, r]));
  if (selected) options.set(selected.id, selected);
  async function apply() {
    if (!selected || busy) return;
    setBusy(true);
    setError('');
    try {
      const versions = await api<
        { definitionId: string; instanceId?: string; reason?: 'MISSING' | 'AMBIGUOUS' }[]
      >('/artifacts/builds/' + encodeURIComponent(selected.id) + '/versions?' + query);
      const results = bindings.map(({ fieldId, definitionId }) => {
        const found = versions.find((v) => v.definitionId === definitionId);
        const name = definitions.data?.find((d) => d.id === definitionId)?.name ?? definitionId;
        return {
          fieldId,
          id: found?.instanceId,
          reason:
            name +
            (found?.reason === 'AMBIGUOUS' ? '有多个候选，请选择具体版本' : '缺少可用版本，请补选'),
        };
      });
      fill(Object.fromEntries(results.map(({ fieldId, id }) => [fieldId, id])));
      setUnresolved(results.filter(({ id }) => !id));
    } catch (e) {
      setError(message(e));
    } finally {
      setBusy(false);
    }
  }
  return (
    <details className="workspace-history-setup">
      <summary>按构建记录填入</summary>
      <ChoicePageControls page={builds} label="查找构建名称或运行 ID" disabled={busy} />
      <div className="workbench-actions">
        <Field label="来源构建">
          <select
            value={selected?.id ?? ''}
            disabled={busy}
            onChange={(e) => {
              setSelected(options.get(e.target.value));
              setError('');
            }}
          >
            <option value="">选择构建记录</option>
            {[...options.values()].map((r) => (
              <option key={r.id} value={r.id}>
                {r.name} · {formatTime(r.createdAt)} · {r.id.slice(0, 8)}
              </option>
            ))}
          </select>
        </Field>
        <button
          type="button"
          className="button secondary"
          disabled={busy || !selected}
          onClick={() => void apply()}
        >
          {busy ? '正在匹配…' : '填入产物版本'}
        </button>
      </div>
      {unresolved
        .filter((item) => !values[item.fieldId])
        .map((item) => (
          <p className="field-note" key={item.fieldId}>
            {item.reason}
          </p>
        ))}
      <ErrorBanner error={error || builds.error || definitions.error} />
    </details>
  );
}
