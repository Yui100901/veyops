import { Pencil } from 'lucide-react';
import { ErrorBanner, Loading, Section } from '../../../components';
import { artifactKindLabel } from '../../delivery/Delivery';
import { deliveryPath, type DeliveryScope } from '../../delivery/delivery-route';
import {
  artifactDefinitionLabel,
  useProjectArtifactDefinitions,
  type ArtifactDefinition,
} from './ArtifactDefinitionPicker';

export function ServiceArtifactLinks({
  definitions,
  serviceId,
  scope,
}: {
  definitions: ArtifactDefinition[];
  serviceId: string;
  scope: DeliveryScope;
}) {
  const linked = definitions.filter(({ serviceIds }) => serviceIds.includes(serviceId));
  if (!linked.length) return <p className="field-note">此服务暂无关联产物。</p>;
  return (
    <ul className="service-artifact-links" aria-label="关联产物">
      {linked.map((definition) => (
        <li key={definition.id}>
          <a
            className="text-link"
            href={
              '#' +
              deliveryPath(definition.projectId, 'artifacts', {
                ...scope,
                serviceId,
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
  );
}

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
      ) : definitions.data ? (
        <ServiceArtifactLinks definitions={definitions.data} serviceId={serviceId} scope={scope} />
      ) : null}
    </Section>
  );
}
