import { refreshResourceLists } from '../../../api';
import type { ProjectDetail } from '../../../models';
import { useResourceRole } from '../../../ResourceCreateLink';
import { CreateCredentialButton, credentialKinds } from '../../infrastructure/CredentialCreateForm';
import { ServerTargetCreateLinks } from '../../operations/CompactTargetPicker';
import { GraphCreateResourceLink } from '../GraphCreateResourceLink';
import type { GraphField } from '../execution-graph-definition';

const projectResources = {
  REPOSITORY: 'repositories',
  SERVICE: 'services',
  ENVIRONMENT_SET: 'environment-sets',
} as const;

export function repeatedResourceTypes(fields: GraphField[]) {
  const seen = new Set<GraphField['type']>();
  const repeated = new Set<GraphField['type']>();
  for (const { type, options, multiple } of fields) {
    if (
      type !== 'CREDENTIAL' &&
      type !== 'TARGETS' &&
      (!Object.hasOwn(projectResources, type) || options?.length)
    )
      continue;
    if (multiple || seen.has(type)) repeated.add(type);
    seen.add(type);
  }
  return repeated;
}

export function GraphFieldCreateActions({
  project,
  types,
  canManageProjectResources,
  credentialTypes,
}: {
  project: ProjectDetail;
  types: ReadonlySet<GraphField['type']>;
  canManageProjectResources?: boolean;
  credentialTypes?: readonly string[];
}) {
  const role = useResourceRole();
  const allowedCredentials = credentialKinds.filter(
    (kind) => !credentialTypes || credentialTypes.includes(kind),
  );
  return (
    <>
      {canManageProjectResources &&
        Object.entries(projectResources).map(
          ([type, resource]) =>
            types.has(type as GraphField['type']) && (
              <GraphCreateResourceLink key={type} project={project} resource={resource} />
            ),
        )}
      {types.has('CREDENTIAL') && role === 'ADMIN' && allowedCredentials.length > 0 && (
        <CreateCredentialButton
          types={allowedCredentials}
          onCreated={() => refreshResourceLists('/credentials')}
        />
      )}
      {types.has('TARGETS') && <ServerTargetCreateLinks />}
    </>
  );
}
