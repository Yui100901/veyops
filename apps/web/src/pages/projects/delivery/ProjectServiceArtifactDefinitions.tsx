import { Pencil } from 'lucide-react';
import { ErrorBanner, Loading, Section } from '../../../components';
import { artifactKindLabel } from '../../delivery/Delivery';
import { deliveryPath, type DeliveryScope } from '../../delivery/delivery-route';
import { artifactDefinitionLabel, useProjectArtifactDefinitions } from './ArtifactDefinitionPicker';

export function ProjectServiceArtifactDefinitions({
  projectId,
  serviceId,
  onEdit,
  scope,
}: {
  projectId: string;
  serviceId: string;
  onEdit?: () => void;
  scope: DeliveryScope;
}) {
  const definitions = useProjectArtifactDefinitions(projectId);
  const linked = (definitions.data ?? []).filter(({ serviceIds }) =>
    serviceIds.includes(serviceId),
  );

  return (
    <Section
      title="关联产物"
      body="compact"
      action={
        onEdit &&
        Boolean(definitions.data?.length) && (
          <button type="button" className="button secondary small edit-action" onClick={onEdit}>
            <Pencil size={14} aria-hidden="true" /> 设置产物关联
          </button>
        )
      }
    >
      <ErrorBanner error={definitions.error} retry={definitions.reload} />
      {definitions.loading ? (
        <Loading />
      ) : linked.length ? (
        <ul className="service-artifact-links">
          {linked.map((definition) => (
            <li key={definition.id}>
              <a
                className="text-link"
                href={
                  '#' +
                  deliveryPath(projectId, 'artifacts', {
                    ...scope,
                    artifactDefinitionId: definition.id,
                  })
                }
              >
                {artifactDefinitionLabel(definition)}
              </a>
              <span className="tag">{artifactKindLabel(definition.kind)}</span>
            </li>
          ))}
        </ul>
      ) : !definitions.error ? (
        <p className="field-note">此服务暂无关联产物。</p>
      ) : null}
    </Section>
  );
}
