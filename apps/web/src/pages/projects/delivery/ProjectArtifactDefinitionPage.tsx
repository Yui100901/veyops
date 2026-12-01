import { ArrowLeft } from 'lucide-react';
import { navigate } from '../../../api';
import { ErrorBanner, Loading, Section } from '../../../components';
import type { ProjectDetail, User } from '../../../models';
import { deliveryPath, type DeliveryScope } from '../../delivery/delivery-route';
import { ArtifactDefinitionForm, useProjectArtifactDefinitions } from './ArtifactDefinitionPicker';

export function ProjectArtifactDefinitionPage({
  project,
  user,
  scope,
}: {
  project: ProjectDetail;
  user: User;
  scope: DeliveryScope;
}) {
  const edit = scope.artifactForm === 'edit';
  const canEdit = !project.archived && user.role !== 'VIEWER';
  const definitions = useProjectArtifactDefinitions(project.id, canEdit && edit);
  const definition = definitions.data?.find(({ id }) => id === scope.artifactDefinitionId);
  const backPath = deliveryPath(project.id, 'artifacts', {
    origin: scope.origin,
    originQuery: scope.originQuery,
    serviceId: scope.serviceId,
    kind: scope.kind,
  });
  const back = () => navigate(backPath);

  return (
    <Section
      title={edit ? '编辑产物' : '新建产物'}
      action={
        <a className="button secondary small" href={'#' + backPath}>
          <ArrowLeft size={15} aria-hidden="true" /> 返回产物列表
        </a>
      }
    >
      {!canEdit ? (
        <ErrorBanner error="当前账号无法编辑此项目的产物。" />
      ) : edit && definitions.loading ? (
        <Loading />
      ) : edit && definitions.error ? (
        <ErrorBanner error={definitions.error} retry={definitions.reload} />
      ) : edit && !definition ? (
        <ErrorBanner error="找不到此项目的产物定义。" />
      ) : (
        <ArtifactDefinitionForm
          key={definition?.id ?? 'new'}
          project={project}
          definition={definition}
          standalone
          onSaved={back}
          onCancel={back}
        />
      )}
    </Section>
  );
}
