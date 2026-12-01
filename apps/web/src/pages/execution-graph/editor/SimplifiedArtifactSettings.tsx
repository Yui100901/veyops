import { Plus } from 'lucide-react';
import { useState } from 'react';
import { useResource } from '../../../api';
import { DeleteIconButton, ErrorBanner, Field } from '../../../components';
import type { ProjectDetail } from '../../../models';
import {
  ArtifactDefinitionPicker,
  useProjectArtifactDefinitions,
  type ArtifactDefinition,
} from '../../projects/delivery/ArtifactDefinitionPicker';
import type { GraphNode } from '../execution-graph-definition';
import {
  isNativeDockerBuild,
  simplifiedArtifactSourceLabels,
  simplifiedArtifactVariable,
  type SimplifiedArtifactSource,
  type SimplifiedInputArtifact,
  type SimplifiedOutputArtifact,
} from '../simplified-flow';
import { GraphFieldValue } from './ExecutionGraphFields';

function nextArtifactKey(definition: ArtifactDefinition, entries: SimplifiedInputArtifact[]) {
  const base = definition.slug
    .toUpperCase()
    .replace(/[^A-Z0-9]+/g, '_')
    .replace(/^_+|_+$/g, '');
  const prefix = (/^[A-Z]/.test(base) ? base : 'ARTIFACT_' + base).slice(0, 60);
  let key = prefix;
  let sequence = 2;
  while (entries.some((entry) => entry.key === key)) key = prefix + '_' + sequence++;
  return key;
}

function AddArtifact({
  project,
  label,
  serviceId,
  excludedIds,
  onAdd,
}: {
  project: ProjectDetail;
  label: string;
  serviceId?: string;
  excludedIds?: string[];
  onAdd: (definition: ArtifactDefinition) => void;
}) {
  const [open, setOpen] = useState(false);
  return open ? (
    <div className="graph-field-card graph-entry-card">
      <ArtifactDefinitionPicker
        project={project}
        label="选择产物"
        serviceId={serviceId}
        excludedIds={excludedIds}
        canCreate
        onChange={(definition) => {
          if (!definition) return;
          onAdd(definition);
          setOpen(false);
        }}
      />
      <div>
        <button type="button" className="button secondary small" onClick={() => setOpen(false)}>
          取消添加
        </button>
      </div>
    </div>
  ) : (
    <button
      type="button"
      className="button secondary small graph-source-add add-action"
      onClick={() => setOpen(true)}
    >
      <Plus size={14} aria-hidden="true" /> {label}
    </button>
  );
}

export function SimplifiedArtifactInputs({
  project,
  serviceId,
  entries,
  canEdit,
  change,
}: {
  project: ProjectDetail;
  serviceId?: string;
  entries: SimplifiedInputArtifact[];
  canEdit: boolean;
  change: (next: SimplifiedInputArtifact[]) => void;
}) {
  return (
    <fieldset className="graph-fields graph-entry-settings" data-graph-node-field="start.artifacts">
      <legend>引用产物</legend>
      <p className="field-note">命令可通过环境变量引用产物的路径或镜像。</p>
      {entries.map((entry, index) => {
        const field = 'start.artifacts.' + index;
        const source = entry.source ?? 'CURRENT';
        const update = (patch: Partial<SimplifiedInputArtifact>) =>
          change(entries.map((item, i) => (i === index ? { ...item, ...patch } : item)));
        return (
          <div
            key={index}
            className="graph-field-card graph-entry-card form-card-with-actions"
            data-graph-node-field={field}
          >
            <div className="form-grid">
              <ArtifactDefinitionPicker
                project={project}
                label="产物"
                fieldId={field + '.artifactDefinitionId'}
                serviceId={serviceId}
                value={entry.artifactDefinitionId}
                canCreate={canEdit}
                disabled={!canEdit}
                required
                onChange={(definition) => {
                  if (definition)
                    update({ artifactDefinitionId: definition.id, artifactId: undefined });
                }}
              />
              <Field label="来源">
                <select
                  data-graph-node-field={field + '.source'}
                  disabled={!canEdit}
                  value={source}
                  onChange={(event) =>
                    update({
                      source: event.target.value as SimplifiedArtifactSource,
                      artifactId: undefined,
                    })
                  }
                >
                  {Object.entries(simplifiedArtifactSourceLabels).map(([value, label]) => (
                    <option key={value} value={value}>
                      {label}
                    </option>
                  ))}
                </select>
              </Field>
              <Field
                label="变量标识"
                hint={'命令引用 $' + simplifiedArtifactVariable(entry.key)}
                required
              >
                <input
                  data-graph-node-field={field + '.key'}
                  readOnly={!canEdit}
                  value={entry.key}
                  maxLength={64}
                  pattern="[A-Z][A-Z0-9_]{0,63}"
                  onChange={(event) => update({ key: event.target.value.toUpperCase() })}
                />
              </Field>
              {source === 'FIXED' && (
                <div data-graph-node-field={field + '.artifactId'}>
                  <GraphFieldValue
                    project={project}
                    field={{ id: field, name: '固定产物版本', type: 'ARTIFACT', required: true }}
                    scope={{ artifactDefinitionId: entry.artifactDefinitionId }}
                    artifactInstancesOnly
                    value={entry.artifactId}
                    disabled={!canEdit}
                    change={(value) =>
                      update({ artifactId: typeof value === 'string' ? value : undefined })
                    }
                  />
                </div>
              )}
            </div>
            {canEdit && (
              <div className="form-card-actions">
                <DeleteIconButton
                  label={'移除引用产物 ' + entry.key}
                  onClick={() => change(entries.filter((_, i) => i !== index))}
                />
              </div>
            )}
          </div>
        );
      })}
      {canEdit && entries.length < 20 && (
        <AddArtifact
          project={project}
          label="添加引用产物"
          serviceId={serviceId}
          onAdd={(definition) =>
            change([
              ...entries,
              { key: nextArtifactKey(definition, entries), artifactDefinitionId: definition.id },
            ])
          }
        />
      )}
    </fieldset>
  );
}

export function SimplifiedArtifactOutputs({
  project,
  flowNodes,
  entries,
  canEdit,
  change,
}: {
  project: ProjectDetail;
  flowNodes: GraphNode[];
  entries: SimplifiedOutputArtifact[];
  canEdit: boolean;
  change: (next: SimplifiedOutputArtifact[]) => void;
}) {
  const [recentDefinitions, setRecentDefinitions] = useState<Record<string, ArtifactDefinition>>(
    {},
  );
  const definitions = useProjectArtifactDefinitions(project.id, entries.length > 0);
  const catalog = new Map(definitions.data?.map((definition) => [definition.id, definition]));
  const definitionOf = (id: string) => catalog.get(id) ?? recentDefinitions[id];
  const dockerBuilds = flowNodes.filter(isNativeDockerBuild);
  const registries = useResource<{ id: string; name: string }[]>(
    entries.some(
      ({ artifactDefinitionId, pushRegistryId }) =>
        pushRegistryId || definitionOf(artifactDefinitionId)?.kind === 'DOCKER_IMAGE',
    )
      ? '/registries'
      : null,
  );
  function rememberDefinition(definition: ArtifactDefinition) {
    setRecentDefinitions((previous) => ({ ...previous, [definition.id]: definition }));
  }

  return (
    <fieldset
      className="graph-fields graph-entry-settings"
      data-graph-node-field="finish.artifacts"
    >
      <legend>登记产物</legend>
      {entries.map((entry, index) => {
        const field = 'finish.artifacts.' + index;
        const definition = definitionOf(entry.artifactDefinitionId);
        const update = (patch: Partial<SimplifiedOutputArtifact>) =>
          change(entries.map((item, i) => (i === index ? { ...item, ...patch } : item)));
        return (
          <div
            key={index}
            className="graph-field-card graph-entry-card form-card-with-actions"
            data-graph-node-field={field}
          >
            <div className="form-grid">
              <ArtifactDefinitionPicker
                project={project}
                label="产物"
                fieldId={field + '.artifactDefinitionId'}
                value={entry.artifactDefinitionId}
                excludedIds={entries
                  .filter((_, i) => i !== index)
                  .map(({ artifactDefinitionId }) => artifactDefinitionId)}
                canCreate={canEdit}
                disabled={!canEdit}
                required
                onChange={(next) => {
                  if (!next || next.id === entry.artifactDefinitionId) return;
                  rememberDefinition(next);
                  update({
                    artifactDefinitionId: next.id,
                    buildNodeId: undefined,
                    pushRegistryId: undefined,
                    pushRepository: undefined,
                  });
                }}
              />
              {definition?.kind === 'DOCKER_IMAGE' && (
                <>
                  <Field
                    label="镜像来源"
                    hint={
                      !entry.buildNodeId
                        ? '脚本生成镜像 ' + definition.slug + ':$VEYOPS_IMAGE_TAG'
                        : undefined
                    }
                  >
                    <select
                      data-graph-node-field={field + '.buildNodeId'}
                      disabled={!canEdit}
                      value={entry.buildNodeId ?? ''}
                      onChange={(event) => update({ buildNodeId: event.target.value || undefined })}
                    >
                      <option value="">执行命令生成的镜像</option>
                      {entry.buildNodeId &&
                        !dockerBuilds.some(({ id }) => id === entry.buildNodeId) && (
                          <option value={entry.buildNodeId} disabled>
                            原构建节点不可用
                          </option>
                        )}
                      {dockerBuilds.map(({ id, name }) => (
                        <option key={id} value={id}>
                          {name}
                        </option>
                      ))}
                    </select>
                  </Field>
                  <Field label="推送到镜像仓库">
                    <select
                      data-graph-node-field={field + '.pushRegistryId'}
                      disabled={!canEdit}
                      value={entry.pushRegistryId ?? ''}
                      onChange={(event) =>
                        update({
                          pushRegistryId: event.target.value || undefined,
                          ...(!event.target.value && { pushRepository: undefined }),
                        })
                      }
                    >
                      <option value="">仅保留在构建服务器</option>
                      {entry.pushRegistryId &&
                        !registries.data?.some(({ id }) => id === entry.pushRegistryId) && (
                          <option value={entry.pushRegistryId} disabled>
                            {registries.loading ? '加载镜像仓库…' : '镜像仓库不可用'}
                          </option>
                        )}
                      {registries.data?.map(({ id, name }) => (
                        <option key={id} value={id}>
                          {name}
                        </option>
                      ))}
                    </select>
                  </Field>
                  {entry.pushRegistryId && (
                    <Field label="仓库路径（可选）" hint="留空使用产物标识。">
                      <input
                        data-graph-node-field={field + '.pushRepository'}
                        readOnly={!canEdit}
                        value={entry.pushRepository ?? ''}
                        maxLength={255}
                        placeholder={definition.slug}
                        onChange={(event) =>
                          update({ pushRepository: event.target.value || undefined })
                        }
                      />
                    </Field>
                  )}
                </>
              )}
            </div>
            {canEdit && (
              <div className="form-card-actions">
                <DeleteIconButton
                  label={'移除登记产物 ' + (definition?.name ?? index + 1)}
                  onClick={() => change(entries.filter((_, i) => i !== index))}
                />
              </div>
            )}
          </div>
        );
      })}
      <ErrorBanner error={registries.error} retry={registries.reload} />
      {canEdit && entries.length < 20 && (
        <AddArtifact
          project={project}
          label="添加登记产物"
          excludedIds={entries.map(({ artifactDefinitionId }) => artifactDefinitionId)}
          onAdd={(definition) => {
            rememberDefinition(definition);
            change([...entries, { artifactDefinitionId: definition.id }]);
          }}
        />
      )}
    </fieldset>
  );
}
