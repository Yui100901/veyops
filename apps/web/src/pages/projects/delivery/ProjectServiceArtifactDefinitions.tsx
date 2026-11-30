import { useRef, useState } from 'react';
import { Pencil } from 'lucide-react';
import { api, message } from '../../../api';
import { ErrorBanner, Loading, Section } from '../../../components';
import { artifactKindLabel } from '../../delivery/Delivery';
import { deliveryPath, type DeliveryScope } from '../../delivery/delivery-route';
import {
  notifyProjectArtifactDefinitionsChanged,
  useProjectArtifactDefinitions,
} from './ArtifactDefinitionPicker';

export function ProjectServiceArtifactDefinitions({
  projectId,
  serviceId,
  canEdit,
  scope,
}: {
  projectId: string;
  serviceId: string;
  canEdit: boolean;
  scope: DeliveryScope;
}) {
  const definitions = useProjectArtifactDefinitions(projectId);
  const linked = (definitions.data ?? []).filter(({ serviceIds }) =>
    serviceIds.includes(serviceId),
  );
  const [selection, setSelection] = useState<string[]>();
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  const saving = useRef(false);
  const editing = canEdit && selection !== undefined;
  const dirty =
    selection !== undefined &&
    (selection.length !== linked.length || linked.some(({ id }) => !selection.includes(id)));

  async function save() {
    if (!selection || !dirty || saving.current) return;
    saving.current = true;
    setBusy(true);
    setError('');
    try {
      await api(
        `/projects/${encodeURIComponent(projectId)}/services/${encodeURIComponent(serviceId)}/artifact-definitions`,
        {
          method: 'PUT',
          body: JSON.stringify({ artifactDefinitionIds: selection }),
        },
      );
      notifyProjectArtifactDefinitionsChanged(projectId);
      setSelection(undefined);
    } catch (cause) {
      setError(message(cause));
    } finally {
      saving.current = false;
      setBusy(false);
    }
  }

  return (
    <Section
      title="关联产物"
      body="compact"
      action={
        canEdit &&
        !editing &&
        !definitions.loading &&
        Boolean(definitions.data?.length) && (
          <button
            type="button"
            className="button secondary small"
            onClick={() => setSelection(linked.map(({ id }) => id))}
          >
            <Pencil size={14} aria-hidden="true" /> 设置产物关联
          </button>
        )
      }
    >
      <ErrorBanner error={definitions.error} retry={definitions.reload} />
      {definitions.loading ? (
        <Loading />
      ) : editing ? (
        <div className="workbench-stack">
          <fieldset className="service-artifact-association" disabled={busy}>
            <legend>选择服务关联的产物</legend>
            {(definitions.data ?? []).map(({ id, name, kind }) => (
              <label className="service-artifact-option" key={id}>
                <input
                  type="checkbox"
                  checked={selection.includes(id)}
                  onChange={(event) => {
                    const checked = event.target.checked;
                    setSelection((current) =>
                      checked ? [...(current ?? []), id] : current?.filter((key) => key !== id),
                    );
                  }}
                />
                <span>{name}</span>
                <span className="tag">{artifactKindLabel(kind)}</span>
              </label>
            ))}
          </fieldset>
          <ErrorBanner error={error} />
          <div className="workbench-actions">
            <button
              type="button"
              className="button primary small"
              disabled={busy || !dirty}
              onClick={() => void save()}
            >
              {busy ? '正在保存…' : '保存关联'}
            </button>
            <button
              type="button"
              className="button secondary small"
              disabled={busy}
              onClick={() => {
                setSelection(undefined);
                setError('');
              }}
            >
              取消
            </button>
          </div>
        </div>
      ) : linked.length ? (
        <ul className="service-artifact-links">
          {linked.map(({ id, name, kind }) => (
            <li key={id}>
              <a
                className="text-link"
                href={
                  '#' + deliveryPath(projectId, 'artifacts', { ...scope, artifactDefinitionId: id })
                }
              >
                {name}
              </a>
              <span className="tag">{artifactKindLabel(kind)}</span>
            </li>
          ))}
        </ul>
      ) : !definitions.error ? (
        <p className="field-note">此服务暂无关联产物。</p>
      ) : null}
    </Section>
  );
}
