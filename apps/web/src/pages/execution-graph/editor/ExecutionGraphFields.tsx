import { useContext, useEffect, useState } from 'react';
import { Plus } from 'lucide-react';
import { formatTime, useResource } from '../../../api';
import { DeleteIconButton, ErrorBanner, Field } from '../../../components';
import { EditableCombobox } from '../../../EditableCombobox';
import { ResourceCreateLink, useResourceRole } from '../../../ResourceCreateLink';
import {
  credentialKinds,
  CredentialSelectField,
  useCredentialChoices,
} from '../../infrastructure/CredentialCreateForm';
import type { DeploymentSelection, ProjectDetail, Repository, Service } from '../../../models';
import {
  DeploymentSelectionPicker,
  selectedDeploymentServers,
  useDeploymentInventory,
} from '../../delivery/DeploymentSelection';
import { ServerSelect } from '../../operations/CompactTargetPicker';
import {
  artifactInstanceId,
  artifactKindLabel,
  artifactLogicalId,
  isDeployableArtifact,
  type Artifact,
  type ArtifactRef,
} from '../../delivery/Delivery';
import { useRepositoryBranches } from '../../projects/repositories/RepositoryBranches';
import {
  artifactDefinitionAvailableForService,
  artifactDefinitionLabel,
  useProjectArtifactDefinitions,
} from '../../projects/delivery/ArtifactDefinitionPicker';
import { GraphResourceDialog } from '../GraphResourceDialog';
import {
  ArtifactSelectionIssue,
  ChoicePageControls,
  SelectedArtifactCheck,
  useChoicePage,
  usePinnedArtifacts,
} from '../run/ArtifactChoicePage';
import { GraphResourceContext } from '../graph-resource-context';
import { GraphCreateResourceLink } from '../GraphCreateResourceLink';
import { GraphFieldCreateActions, repeatedResourceTypes } from './GraphFieldCreateActions';
import { graphPresetTypePatch, matchingGraphPreset, presetReference } from './graph-field-presets';
import { graphKey } from '../execution-graph-definition';
import type { EnvironmentSetSummary } from '../../projects/environments/ProjectEnvironmentSets';
import type {
  GraphArtifactType,
  GraphBinding,
  GraphCatalog,
  GraphField,
  GraphFieldType,
  GraphMissingPolicy,
} from '../execution-graph-definition';

export const artifactTypes: { value: GraphArtifactType; label: string }[] = [
  { value: 'FILE', label: '文件' },
  { value: 'DIRECTORY', label: '目录' },
  { value: 'DOCKER_IMAGE', label: 'Docker 镜像' },
];

export type FieldScope = {
  repositoryId?: string;
  environmentId?: string;
  serviceId?: string;
  targets?: DeploymentSelection;
  deliveryMethod?: 'FILE' | 'COMPOSE';
  artifactDefinitionId?: string;
};

interface ValueProps {
  project: ProjectDetail;
  field: GraphField;
  value: unknown;
  change: (value: unknown) => void;
  disabled?: boolean;
  scope?: FieldScope;
  canManageProjectResources?: boolean;
  checkRequired?: boolean;
  repositoryAddress?: boolean;
  artifactInstancesOnly?: boolean;
  credentialTypes?: readonly string[];
  compactTargets?: boolean;
  useRepositoryDefault?: boolean;
}

function stringValue(value: unknown) {
  return typeof value === 'string' ? value : '';
}

export function referenceId(value: unknown) {
  if (value && typeof value === 'object') {
    if ('serviceId' in value) return stringValue(value.serviceId);
    if ('artifactId' in value) return stringValue(value.artifactId);
    if ('id' in value) return stringValue(value.id);
  }
  return stringValue(value);
}

export function ResourceSelect({
  label,
  hint,
  options,
  value,
  change,
  disabled,
  required,
  empty = '请选择',
}: {
  label: string;
  hint?: string;
  options: { id: string; name: string }[];
  value: unknown;
  change: (value: string | undefined) => void;
  disabled?: boolean;
  required?: boolean;
  empty?: string;
}) {
  const selected = referenceId(value);
  return (
    <Field label={label} hint={hint}>
      <select
        aria-label={label}
        required={required}
        disabled={disabled}
        value={selected}
        onChange={(event) => change(event.target.value || undefined)}
      >
        <option value="">{empty}</option>
        {selected && !options.some(({ id }) => id === selected) && (
          <option value={selected} disabled>
            原有引用不可用
          </option>
        )}
        {options.map(({ id, name }) => (
          <option value={id} key={id}>
            {name}
          </option>
        ))}
      </select>
    </Field>
  );
}

function ProjectResourceValue({
  project,
  field,
  value,
  change,
  disabled,
  canManageProjectResources,
  checkRequired,
  repositoryAddress,
}: ValueProps) {
  const context = useContext(GraphResourceContext);
  const [open, setOpen] = useState(false);
  const [addedRepository, setAddedRepository] = useState<Repository>();
  const [addedService, setAddedService] = useState<Service>();
  const repositories =
    addedRepository && !project.repositories.some(({ id }) => id === addedRepository.id)
      ? [...project.repositories, addedRepository]
      : project.repositories;
  const services =
    addedService && !project.services.some(({ id }) => id === addedService.id)
      ? [...project.services, addedService]
      : project.services;
  const repository = field.type === 'REPOSITORY';
  const options = (repository ? repositories : services).filter(
    ({ id }) => !field.options || field.options.includes(id),
  );
  const selected = referenceId(value);
  const addressKey = (url: string) =>
    url
      .trim()
      .replace(/\/+$/, '')
      .replace(/\.git$/i, '');
  const matchingAddresses = repository
    ? repositories.filter(({ cloneUrl }) => addressKey(cloneUrl) === addressKey(selected))
    : [];
  const byAddress = matchingAddresses.length === 1 ? matchingAddresses[0] : undefined;
  const canCreate =
    canManageProjectResources &&
    context &&
    !disabled &&
    context.role !== 'VIEWER' &&
    !!project.id &&
    !project.archived &&
    !field.options?.length;

  function setRepository(item: Repository) {
    change(repositoryAddress ? item.cloneUrl : item.id);
  }

  return (
    <>
      <ResourceSelect
        label={field.name}
        options={options}
        value={byAddress ? byAddress.id : selected}
        change={(id) => {
          if (repository) {
            const item = repositories.find((repo) => repo.id === id);
            if (item) setRepository(item);
            else change(undefined);
          } else change(id ? { serviceId: id } : undefined);
        }}
        disabled={disabled}
        required={checkRequired && field.required}
        empty={repository ? '选择项目仓库' : '选择项目服务'}
      />
      {canCreate && (
        <button
          type="button"
          className="button secondary small add-action graph-resource-add"
          onClick={() => setOpen(true)}
        >
          <Plus size={14} aria-hidden="true" /> {repository ? '添加项目仓库' : '添加项目服务'}
        </button>
      )}
      {canCreate &&
        open &&
        (repository ? (
          <GraphResourceDialog
            kind="repository"
            project={project}
            role={context.role}
            onClose={() => setOpen(false)}
            onSaved={(item) => {
              setAddedRepository(item);
              setRepository(item);
              setOpen(false);
              void context.reload();
            }}
          />
        ) : (
          <GraphResourceDialog
            kind="service"
            project={project}
            role={context.role}
            onClose={() => setOpen(false)}
            onSaved={(item) => {
              setAddedService(item);
              change({ serviceId: item.id });
              setOpen(false);
              void context.reload();
            }}
          />
        ))}
    </>
  );
}

const branchRefreshCooldown = 3_000;

function GitVersionValue({
  project,
  field,
  value,
  change,
  disabled,
  scope,
  checkRequired,
  useRepositoryDefault,
}: ValueProps) {
  const current = value as { kind?: string; value?: string } | undefined;
  const kind = current?.kind ?? (useRepositoryDefault ? 'DEFAULT' : 'BRANCH');
  const trackBranches = kind === 'BRANCH' || kind === 'DEFAULT';
  const repositoryPath = scope?.repositoryId
    ? '/projects/' + project.id + '/repositories/' + scope.repositoryId
    : null;
  const branches = useRepositoryBranches(trackBranches ? repositoryPath : null);
  const { refresh } = branches;
  useEffect(() => {
    if (kind === 'BRANCH' && !disabled) void refresh(branchRefreshCooldown);
  }, [disabled, kind, refresh]);
  const branchError = branches.syncError || branches.data?.error || branches.error;
  const defaultBranch = branches.data
    ? branches.data.defaultBranch
    : project.repositories.find(({ id }) => id === scope?.repositoryId)?.defaultBranch;
  return (
    <div className="graph-fields">
      <div className="graph-field-pair">
        <Field label={field.name}>
          <select
            value={kind}
            disabled={disabled}
            onChange={(event) => {
              const kind = event.target.value;
              change(kind === 'DEFAULT' ? undefined : { kind, value: '' });
            }}
          >
            {useRepositoryDefault && (
              <option value="DEFAULT">
                仓库默认分支{defaultBranch ? `（${defaultBranch}）` : ''}
              </option>
            )}
            <option value="BRANCH">分支</option>
            <option value="TAG">标签</option>
            <option value="COMMIT">提交 SHA</option>
          </select>
        </Field>
        {kind === 'BRANCH' ? (
          <Field label="分支名称">
            <EditableCombobox
              required={checkRequired && (field.required || value !== undefined)}
              disabled={disabled}
              value={current?.value ?? ''}
              options={(branches.data?.branches ?? []).map(({ name }) => ({ value: name }))}
              onChange={(value) => change({ kind, value })}
              onOpen={() => void refresh(branchRefreshCooldown)}
              placeholder="搜索或输入分支"
              emptyLabel={
                branches.syncing
                  ? '正在获取分支…'
                  : branchError
                    ? '分支列表暂不可用，可直接输入分支'
                    : undefined
              }
            />
          </Field>
        ) : kind !== 'DEFAULT' ? (
          <Field label={kind === 'TAG' ? '标签名称' : '完整提交 SHA'}>
            <input
              required={checkRequired && (field.required || value !== undefined)}
              disabled={disabled}
              value={current?.value ?? ''}
              pattern={kind === 'COMMIT' ? '(?:[0-9a-fA-F]{40}|[0-9a-fA-F]{64})' : undefined}
              onChange={(event) => change({ kind, value: event.target.value })}
            />
          </Field>
        ) : null}
      </div>
      {repositoryPath &&
        trackBranches &&
        !disabled &&
        (branches.syncing ? (
          <span className="field-note" role="status">
            正在获取远端分支…
          </span>
        ) : branchError ? (
          <ErrorBanner error={`无法获取远端分支。${branchError}`} />
        ) : kind === 'BRANCH' &&
          branches.data?.status === 'CURRENT' &&
          !branches.data.branches.length ? (
          <span className="field-note" role="status">
            远端仓库暂无分支。
          </span>
        ) : null)}
      {!useRepositoryDefault && !field.required && value !== undefined && !disabled && (
        <button type="button" className="button secondary small" onClick={() => change(undefined)}>
          清除版本
        </button>
      )}
    </div>
  );
}

const legacyArtifactVersions = 'unclassified';

function ArtifactValue({
  project,
  field,
  value,
  change,
  disabled,
  scope,
  checkRequired,
  artifactInstancesOnly,
}: ValueProps) {
  const [selectedDefinition, setSelectedDefinition] = useState<string>();
  const legacyOnly = !scope?.artifactDefinitionId && selectedDefinition === legacyArtifactVersions;
  const definitionId = scope?.artifactDefinitionId || (legacyOnly ? undefined : selectedDefinition);
  const definitions = useProjectArtifactDefinitions(
    project.id,
    Boolean(project.id && (artifactInstancesOnly || scope?.artifactDefinitionId)),
  );
  const query = new URLSearchParams({ projectId: project.id });
  if (scope?.serviceId) query.set('serviceId', scope.serviceId);
  if (definitionId) query.set('artifactDefinitionId', definitionId);
  if (legacyOnly) query.set('unclassified', 'true');
  const requestedKind =
    field.artifactType ?? (scope?.deliveryMethod === 'COMPOSE' ? 'DOCKER_IMAGE' : undefined);
  if (requestedKind) query.set('kind', requestedKind);
  const eligibleDefinitions = (definitions.data ?? []).filter(
    (item) =>
      artifactDefinitionAvailableForService(item, scope?.serviceId) &&
      (!requestedKind || item.kind === requestedKind) &&
      (!field.acceptedArtifactTypes || field.acceptedArtifactTypes.includes(item.kind)) &&
      (scope?.deliveryMethod !== 'FILE' || item.kind !== 'DOCKER_IMAGE'),
  );
  const fixedDefinition = scope?.artifactDefinitionId
    ? eligibleDefinitions.find(({ id }) => id === scope.artifactDefinitionId)
    : undefined;
  const selected = (Array.isArray(value) ? value : [value])
    .map((item) => {
      const id = referenceId(item);
      return id && item && typeof item === 'object' && 'instanceId' in item && item.instanceId
        ? id + ':' + stringValue(item.instanceId)
        : id;
    })
    .filter(Boolean);
  const selectName =
    artifactInstancesOnly &&
    !scope?.artifactDefinitionId &&
    (eligibleDefinitions.length > 0 || Boolean(selectedDefinition));
  const awaitingName = selectName && !selectedDefinition && !selected.length;
  const awaitingCatalog =
    artifactInstancesOnly && !definitionId && definitions.loading && !selected.length;
  const named = Boolean(artifactInstancesOnly && definitionId && !scope?.deliveryMethod);
  const choiceQuery = new URLSearchParams(query);
  choiceQuery.set('purpose', named ? 'NAMED' : 'DEPLOY');
  const versions = useChoicePage<Artifact>(
    '/artifacts/choices',
    project.id && !awaitingName && !awaitingCatalog ? choiceQuery : null,
  );
  const pinned = usePinnedArtifacts(query, selected, JSON.stringify(scope?.targets ?? null));
  const inventory = useDeploymentInventory();
  const servers = new Set([
    ...(scope?.targets?.serverIds ?? []),
    ...(inventory.groups.data ?? [])
      .filter(({ id }) => scope?.targets?.groupIds?.includes(id))
      .flatMap(({ serverIds }) => serverIds),
  ]);
  const pendingTargets = !!scope?.targets?.groupIds?.length && inventory.groups.loading;
  const groups = new Map<string, Artifact[]>();
  const serverNames = new Map((inventory.servers.data ?? []).map(({ id, name }) => [id, name]));
  const isRegistry = (artifact: Artifact) =>
    artifact.physical?.location === 'REGISTRY' || artifact.storageType === 'REGISTRY_IMAGE';
  const targetOf = (artifact: Artifact) =>
    isRegistry(artifact) ? undefined : (artifact.serverId ?? artifact.physical?.serverId);
  const candidates = new Map(
    [...(versions.data?.items ?? []), ...pinned.data].map((item) => [item.id, item]),
  );
  for (const artifact of candidates.values()) {
    const server = targetOf(artifact);
    const kind = artifact.kind ?? artifact.artifactType;
    if (
      !(named ? artifact.namedInputAvailable : isDeployableArtifact(artifact)) ||
      (requestedKind && requestedKind !== kind) ||
      (field.acceptedArtifactTypes && !field.acceptedArtifactTypes.some((type) => type === kind)) ||
      (scope?.deliveryMethod === 'FILE' && kind === 'DOCKER_IMAGE') ||
      (scope?.serviceId &&
        !artifact.artifactDefinitionId &&
        artifact.serviceId !== scope.serviceId) ||
      (definitionId && artifact.artifactDefinitionId !== definitionId) ||
      (legacyOnly && artifact.artifactDefinitionId) ||
      (server &&
        servers.size > 0 &&
        !servers.has(server) &&
        (!artifactInstancesOnly || (!named && kind === 'DOCKER_IMAGE')))
    )
      continue;
    const id = artifactLogicalId(artifact);
    const group = groups.get(id);
    if (group) group.push(artifact);
    else groups.set(id, [artifact]);
  }
  const selectable = new Map<string, { name: string; ref: ArtifactRef }>();
  const definitionLabels = new Map(
    (definitions.data ?? []).map((definition) => [
      definition.id,
      artifactDefinitionLabel(definition),
    ]),
  );
  for (const [artifactId, instances] of groups) {
    const artifact = instances[0]!;
    const title = [
      !definitionId &&
        ((artifact.artifactDefinitionId && definitionLabels.get(artifact.artifactDefinitionId)) ??
          artifact.displayName ??
          artifact.name),
      artifactKindLabel(artifact.kind ?? artifact.artifactType),
      artifact.graphFlowName,
      (artifact.graphRunId ?? artifact.pipelineRunId)?.slice(0, 8),
      artifact.id.slice(0, 8),
      artifact.sourceCommit?.slice(0, 12),
      formatTime(artifact.createdAt),
    ]
      .filter(Boolean)
      .join(' · ');
    const selectableInstances = instances.filter(
      (instance) =>
        targetOf(instance) || !servers.size || instance.downloadAvailable || isRegistry(instance),
    );
    const compatible =
      !servers.size ||
      selectableInstances.some((item) => !targetOf(item)) ||
      [...servers].every((server) => selectableInstances.some((item) => targetOf(item) === server));
    if (!artifactInstancesOnly && selectableInstances.length && compatible)
      selectable.set(artifactId, {
        name: title + ' · ' + selectableInstances.length + ' 个实例',
        ref: { artifactId },
      });
    if (
      artifactInstancesOnly ||
      (!compatible && field.multiple) ||
      (!field.multiple && selectableInstances.length > 1 && servers.size <= 1)
    )
      for (const instance of selectableInstances) {
        const instanceId = artifactInstanceId(instance);
        const server = targetOf(instance);
        const location = isRegistry(instance)
          ? '镜像仓库'
          : server
            ? (serverNames.get(server) ?? instance.serverName ?? server)
            : '管理端';
        const crossesServers =
          artifactInstancesOnly &&
          server &&
          servers.size > 0 &&
          (servers.size > 1 || !servers.has(server)) &&
          (named || ['FILE', 'DIRECTORY'].includes(instance.kind ?? instance.artifactType));
        selectable.set(artifactInstancesOnly ? instanceId : artifactId + ':' + instanceId, {
          name: title + ' · ' + location + (crossesServers ? ' → 跨服务器分发' : ''),
          ref: { artifactId, instanceId },
        });
      }
  }
  const rows = [...selectable].map(([id, { name }]) => ({ id, name }));
  const stale = selected.filter((id) => !selectable.has(id));
  const latest = field.selection === 'LATEST_COMPATIBLE';
  const versionLabel =
    artifactInstancesOnly && (definitionId || selectName) ? '产物版本' : field.name;
  const versionDisabled =
    disabled || versions.loading || pendingTargets || awaitingName || awaitingCatalog;
  return (
    <>
      {scope?.artifactDefinitionId ? (
        <p className="field-note">
          产物 ·{' '}
          {fixedDefinition
            ? artifactDefinitionLabel(fixedDefinition)
            : definitions.loading
              ? '加载中…'
              : '当前不可用'}
        </p>
      ) : selectName ? (
        <ResourceSelect
          label="产物"
          options={[
            ...eligibleDefinitions.map((definition) => ({
              id: definition.id,
              name: artifactDefinitionLabel(definition),
            })),
            { id: legacyArtifactVersions, name: '历史未归类版本' },
          ]}
          value={selectedDefinition}
          disabled={disabled || definitions.loading}
          required={checkRequired && field.required && !latest && !selected.length}
          empty="先选择产物"
          change={(next) => {
            setSelectedDefinition(next);
            change(undefined);
          }}
        />
      ) : null}
      <ErrorBanner error={definitions.error} retry={definitions.reload} />
      {!disabled && !awaitingName && !awaitingCatalog && <ChoicePageControls page={versions} />}
      {field.multiple ? (
        <Field
          label={versionLabel}
          hint={latest ? '不选择时，预览会锁定最新兼容产物。' : '可按目标选择一组产物。'}
        >
          <select
            multiple
            size={Math.min(5, Math.max(2, rows.length))}
            aria-label={versionLabel}
            disabled={versionDisabled}
            required={checkRequired && field.required && !latest}
            value={selected}
            onChange={(event) => {
              const choices = Array.from(
                event.target.selectedOptions,
                ({ value }) => selectable.get(value)?.ref,
              ).filter((option): option is ArtifactRef => !!option);
              change(choices.length ? choices : undefined);
            }}
          >
            {stale.map((id) => (
              <option key={id} value={id} disabled>
                已选产物不可用
              </option>
            ))}
            {rows.map(({ id, name }) => (
              <option key={id} value={id}>
                {name}
              </option>
            ))}
          </select>
        </Field>
      ) : (
        <ResourceSelect
          label={versionLabel}
          hint={
            artifactInstancesOnly && scope?.deliveryMethod === 'FILE'
              ? '可选择其他服务器上的文件或目录产物，启动后会自动分发。'
              : undefined
          }
          options={rows}
          value={selected[0]}
          change={(id) => {
            const ref = id ? selectable.get(id)?.ref : undefined;
            change(artifactInstancesOnly ? ref?.instanceId : ref);
          }}
          disabled={versionDisabled}
          required={checkRequired && field.required && !latest}
          empty={
            latest
              ? '使用最新兼容产物'
              : awaitingName
                ? '先选择产物'
                : definitionId || selectName
                  ? '选择产物版本'
                  : '选择已有产物'
          }
        />
      )}
      {!versionDisabled && !rows.length && (
        <p className="field-note">
          {versions.text.trim()
            ? '没有找到匹配的版本或来源运行。'
            : artifactInstancesOnly && field.required
              ? '没有匹配的可用产物。请先运行构建生成产物版本。'
              : '没有匹配的可用产物。'}
        </p>
      )}
      <ArtifactSelectionIssue
        error={pinned.error}
        item={pinned.data.find((item) =>
          stale.some((id) =>
            [item.id, artifactLogicalId(item), artifactLogicalId(item) + ':' + item.id].includes(
              id,
            ),
          ),
        )}
      />
      <ErrorBanner error={versions.error} retry={versions.reload} />
      {checkRequired && named && selected.length === 1 && (
        <SelectedArtifactCheck
          projectId={project.id}
          instanceId={selected[0]!}
          serverIds={[...servers]}
        />
      )}
    </>
  );
}

function TargetsValue({
  project,
  field,
  value,
  change,
  disabled,
  checkRequired,
  compactTargets,
  canManageProjectResources,
}: ValueProps) {
  const single = field.purpose === 'BUILD_TARGETS';
  const inventory = useDeploymentInventory();
  const selection = (value ?? {}) as DeploymentSelection;
  const serverNames = new Map((inventory.servers.data ?? []).map(({ id, name }) => [id, name]));
  const groupNames = new Map((inventory.groups.data ?? []).map(({ id, name }) => [id, name]));
  const memberNames = selectedDeploymentServers(selection, inventory.groups.data ?? []).map(
    (id) => serverNames.get(id) ?? id,
  );
  if (single) {
    const { servers, groups } = inventory;
    const groupPrefix = 'group:';
    const selected =
      selection?.serverIds?.length === 1 && !selection.groupIds?.length
        ? selection.serverIds[0]
        : selection?.groupIds?.length === 1 && !selection.serverIds?.length
          ? groupPrefix + selection.groupIds[0]
          : undefined;
    return (
      <>
        <Field label={field.name} required={checkRequired && field.required}>
          <ServerSelect
            servers={servers.data ?? []}
            groups={groups.data ?? []}
            groupValue={({ id, serverIds }) =>
              !compactTargets || serverIds.length === 1 ? groupPrefix + id : undefined
            }
            emptyText={compactTargets ? '选择服务器或单机分组' : '选择服务器或分组'}
            unavailableText="已选目标不可用"
            value={selected ?? ''}
            onChange={({ target: { value: id } }) =>
              change(
                id
                  ? id.startsWith(groupPrefix)
                    ? { groupIds: [id.slice(groupPrefix.length)] }
                    : { serverIds: [id] }
                  : undefined,
              )
            }
            disabled={disabled || servers.loading || groups.loading}
            required={checkRequired && field.required}
          />
        </Field>
        {!disabled && canManageProjectResources !== false && servers.data?.length === 0 && (
          <ResourceCreateLink href="#/servers?new=server" adminOnly onReturn={servers.reload}>
            添加服务器
          </ResourceCreateLink>
        )}
        {compactTargets && selected?.startsWith(groupPrefix) && memberNames.length > 0 && (
          <details className="graph-target-members">
            <summary>查看分组成员 · {memberNames.length} 台</summary>
            <p className="field-note">{memberNames.join('、')}</p>
          </details>
        )}
        {!selected && Boolean(selection?.serverIds?.length || selection?.groupIds?.length) && (
          <p className="field-note">原有构建目标包含多项。可改选一台服务器或一个分组。</p>
        )}
        <ErrorBanner error={servers.error} retry={servers.reload} />
        <ErrorBanner error={groups.error} retry={groups.reload} />
      </>
    );
  }
  if (compactTargets) {
    const selectedNames = [
      ...(selection.serverIds ?? []).map((id) => serverNames.get(id) ?? id),
      ...(selection.groupIds ?? []).map((id) => groupNames.get(id) ?? id),
    ];
    return (
      <details className="graph-field-card graph-target-members">
        <summary>
          <strong>{field.name}</strong>
          <span className="field-note">
            {selectedNames.length
              ? `${selectedNames.join('、')} · ${memberNames.length} 台`
              : '选择目标'}
          </span>
        </summary>
        <DeploymentSelectionPicker
          projectId={project.id}
          showCreateActions={canManageProjectResources !== false}
          inventory={inventory}
          value={selection}
          onChange={change}
          disabled={disabled}
        />
      </details>
    );
  }
  return (
    <>
      <strong>{field.name}</strong>
      <DeploymentSelectionPicker
        projectId={project.id}
        showCreateActions={canManageProjectResources !== false}
        inventory={inventory}
        value={selection}
        onChange={change}
        disabled={disabled}
      />
    </>
  );
}

function CredentialsValue({
  field,
  value,
  change,
  disabled,
  checkRequired,
  credentialTypes,
  canManageProjectResources,
}: ValueProps) {
  const credentials = useCredentialChoices();
  const role = useResourceRole();
  const selection = referenceId(value);
  const types = credentialKinds.filter(
    (type) => !credentialTypes || credentialTypes.includes(type),
  );
  const choices = (credentials.data ?? []).filter(
    ({ type, status }) =>
      status === 'ACTIVE' && (!credentialTypes || credentialTypes.includes(type)),
  );
  return (
    <>
      <CredentialSelectField
        label={field.name}
        types={types}
        value={selection}
        onChange={(event) => change(event.target.value || undefined)}
        onCreated={
          role === 'ADMIN' && !disabled && canManageProjectResources !== false && types.length > 0
            ? (item) => {
                credentials.includeCreated(item);
                change(item.id);
              }
            : undefined
        }
        disabled={disabled}
        required={checkRequired && field.required}
      >
        <option value="">选择凭据引用</option>
        {selection && !choices.some(({ id }) => id === selection) && (
          <option value={selection} disabled>
            原有引用不可用
          </option>
        )}
        {choices.map(({ id, name }) => (
          <option value={id} key={id}>
            {name}
          </option>
        ))}
      </CredentialSelectField>
      <ErrorBanner error={credentials.error} retry={credentials.reload} />
    </>
  );
}

export function useProjectEnvironmentSets(projectId: string, active = true) {
  return useResource<EnvironmentSetSummary[]>(
    active ? `/projects/${encodeURIComponent(projectId)}/environment-sets` : null,
  );
}

function EnvironmentSetValue({
  project,
  field,
  value,
  disabled,
  canManageProjectResources,
  checkRequired,
  change,
}: ValueProps) {
  const sets = useProjectEnvironmentSets(project.id);
  const options = (sets.data ?? []).filter(
    ({ id }) => !field.options || field.options.includes(id),
  );
  return (
    <>
      <ResourceSelect
        label={field.name}
        options={options}
        value={value}
        change={change}
        disabled={disabled || sets.loading}
        required={checkRequired && field.required}
        empty={field.required ? '选择变量集合' : '不使用变量集合'}
      />
      {canManageProjectResources && !disabled && !field.options?.length && (
        <GraphCreateResourceLink
          project={project}
          resource="environment-sets"
          onReturn={sets.reload}
        />
      )}
      <ErrorBanner error={sets.error} retry={sets.reload} />
    </>
  );
}

export function GraphFieldValue(props: ValueProps) {
  const { project, field, value, change, disabled, checkRequired } = props;
  const required = checkRequired && field.required;
  if (field.multiple && field.type !== 'ARTIFACT') {
    const values = Array.isArray(value) ? value : [];
    const shared = repeatedResourceTypes([field]);
    return (
      <fieldset className="graph-fields" disabled={disabled}>
        <legend>{field.name}</legend>
        {values.map((item, index) => (
          <div key={index} className="form-card-with-actions">
            <div className="graph-fields">
              <GraphFieldValue
                {...props}
                canManageProjectResources={
                  shared.has(field.type) ? false : props.canManageProjectResources
                }
                field={{ ...field, name: '第 ' + (index + 1) + ' 项', multiple: false }}
                value={item}
                change={(next) =>
                  change(values.map((current, i) => (i === index ? next : current)))
                }
              />
            </div>
            <div className="form-card-actions">
              <DeleteIconButton
                label={'移除第 ' + (index + 1) + ' 项'}
                onClick={() => change(values.filter((_, i) => i !== index))}
              />
            </div>
          </div>
        ))}
        <div className="workbench-actions">
          <button
            type="button"
            className="button secondary small add-action"
            onClick={() => change([...values, field.type === 'BOOLEAN' ? false : ''])}
          >
            <Plus size={14} /> 添加一项
          </button>
          {!disabled && props.canManageProjectResources !== false && (
            <GraphFieldCreateActions
              project={project}
              types={shared}
              canManageProjectResources={props.canManageProjectResources}
              credentialTypes={props.credentialTypes}
            />
          )}
        </div>
      </fieldset>
    );
  }
  if (field.type === 'REPOSITORY' || field.type === 'SERVICE')
    return <ProjectResourceValue {...props} />;
  if (field.type === 'GIT_REF') return <GitVersionValue {...props} />;
  if (field.type === 'ARTIFACT') return <ArtifactValue {...props} />;
  if (field.type === 'TARGETS') return <TargetsValue {...props} />;
  if (field.type === 'CREDENTIAL') return <CredentialsValue {...props} />;
  if (field.type === 'ENVIRONMENT_SET') return <EnvironmentSetValue {...props} />;
  if (field.type === 'ENVIRONMENT') {
    const options = project.environments.filter(
      ({ id }) => !field.options || field.options.includes(id),
    );
    return (
      <ResourceSelect
        label={field.name}
        options={options}
        value={value}
        change={change}
        disabled={disabled}
        required={required}
      />
    );
  }
  if (field.type === 'BOOLEAN' || field.type === 'GIT_FETCH_MODE' || field.options?.length) {
    const choices =
      field.type === 'GIT_FETCH_MODE' ? ['LATEST', 'FULL'] : (field.options ?? [true, false]);
    return (
      <Field label={field.name}>
        <select
          aria-label={field.name}
          disabled={disabled}
          required={required}
          value={value === undefined ? '' : JSON.stringify(value)}
          onChange={(event) =>
            change(choices.find((item) => JSON.stringify(item) === event.target.value))
          }
        >
          <option value="">请选择</option>
          {choices.map((item) => (
            <option value={JSON.stringify(item)} key={JSON.stringify(item)}>
              {field.type === 'GIT_FETCH_MODE'
                ? item === 'FULL'
                  ? '拉取完整历史'
                  : '只拉取选定提交（浅拉取）'
                : typeof item === 'boolean'
                  ? item
                    ? '是'
                    : '否'
                  : String(item)}
            </option>
          ))}
        </select>
      </Field>
    );
  }
  return (
    <Field label={field.name}>
      <input
        aria-label={field.name}
        type={field.type === 'NUMBER' ? 'number' : 'text'}
        step={field.type === 'NUMBER' ? 'any' : undefined}
        placeholder={field.type === 'PATH' ? '相对工作区路径' : undefined}
        required={required && (field.type !== 'TEXT' || value !== '')}
        disabled={disabled}
        value={typeof value === 'number' ? value : stringValue(value)}
        onChange={(event) =>
          change(
            event.target.value
              ? field.type === 'NUMBER'
                ? Number(event.target.value)
                : event.target.value
              : field.type === 'TEXT'
                ? ''
                : undefined,
          )
        }
      />
      {field.type === 'TEXT' && !disabled && value === undefined && (
        <button type="button" className="button secondary small" onClick={() => change('')}>
          使用空字符串
        </button>
      )}
    </Field>
  );
}

export function GraphFieldEditor({
  type,
  fields,
  catalog,
  project,
  disabled,
  change,
  title,
  allowRuntimeOverride,
}: {
  type: 'input' | 'output';
  fields: GraphField[];
  catalog?: GraphCatalog;
  project: ProjectDetail;
  disabled?: boolean;
  change: (fields: GraphField[]) => void;
  title?: string;
  allowRuntimeOverride?: boolean;
}) {
  const [preset, setPreset] = useState('');
  const isInput = type === 'input';
  const standards = isInput ? catalog?.inputPresets : catalog?.outputPresets;
  const fieldTypes = catalog?.fieldTypes;
  const editorFields = fields.map((field) => ({
    ...field,
    ...graphPresetTypePatch(field, matchingGraphPreset(field.referenceName, catalog, isInput)),
  }));
  const shared = repeatedResourceTypes(
    isInput ? editorFields.filter((field) => !field.selection) : [],
  );
  function add() {
    const standard = standards?.find(({ id }) => id === preset);
    if (!standard && preset !== 'custom') return;
    const id =
      standard && !fields.some((field) => field.id === standard.id)
        ? standard.id
        : graphKey('field');
    const base = standard ? presetReference(standard) : isInput ? 'INPUT' : 'OUTPUT';
    let referenceName = base;
    for (
      let i = 2;
      fields.some((field) => (field.referenceName ?? field.id) === referenceName);
      i++
    )
      referenceName = base + '_' + i;
    change([
      ...fields,
      {
        ...(standard ?? {
          name: '自定义' + (isInput ? '输入' : '输出'),
          type: 'TEXT' as const,
          required: true,
        }),
        id,
        referenceName,
      },
    ]);
    setPreset('');
  }
  function patch(id: string, value: Partial<GraphField>) {
    change(
      fields.map((row) => {
        if (row.id !== id) return row;
        const reference = Object.hasOwn(value, 'referenceName')
          ? value.referenceName
          : row.referenceName;
        const standard = matchingGraphPreset(reference, catalog, isInput);
        return { ...row, ...graphPresetTypePatch(row, standard), ...value };
      }),
    );
  }
  return (
    <section className="graph-fields">
      <h4>{title ?? (isInput ? '运行输入' : '结束输出')}</h4>
      {editorFields.map((field) => (
        <details className="graph-field-card" data-graph-field={field.id} key={field.id}>
          <summary>
            {field.name}{' '}
            <small>
              {' '}
              · {fieldTypes?.[field.type] ?? field.type}
              {field.required === false ? ' · 选填' : ' · 必填'}
              {field.multiple ? ' · 多值' : ' · 单值'}
              {field.source === 'CURRENT_RUN' && ' · 本次运行产出'}
            </small>
          </summary>
          <div className="form-card-with-actions">
            <div className="graph-fields">
              <Field label="显示名称">
                <input
                  disabled={disabled}
                  maxLength={100}
                  value={field.name}
                  onChange={(event) => patch(field.id, { name: event.target.value })}
                />
              </Field>
              <Field label="引用名称" hint="建议使用大写英文与下划线。改名后原有绑定仍有效。">
                <input
                  disabled={disabled}
                  maxLength={64}
                  value={field.referenceName ?? ''}
                  onChange={(event) =>
                    patch(field.id, { referenceName: event.target.value || undefined })
                  }
                />
              </Field>
              <Field label="数据类型">
                <select
                  disabled={
                    disabled || Boolean(matchingGraphPreset(field.referenceName, catalog, isInput))
                  }
                  value={field.type}
                  onChange={(event) =>
                    patch(field.id, {
                      type: event.target.value as GraphFieldType,
                      required: true,
                      defaultValue: undefined,
                      artifactType: undefined,
                      selection: undefined,
                      source: undefined,
                      options: undefined,
                      multiple: undefined,
                    })
                  }
                >
                  {Object.entries(fieldTypes ?? { [field.type]: field.type })
                    .filter(([id]) => isInput || id !== 'CREDENTIAL')
                    .map(([id, label]) => (
                      <option value={id} key={id}>
                        {label}
                      </option>
                    ))}
                </select>
              </Field>
              {!!field.options?.length && (
                <p className="field-note">可用值 {field.options.length} 项</p>
              )}
              {field.type === 'ARTIFACT' && (
                <Field label="产物类型">
                  <select
                    disabled={disabled}
                    value={field.artifactType ?? ''}
                    onChange={(event) =>
                      patch(field.id, {
                        artifactType: (event.target.value || undefined) as
                          GraphArtifactType | undefined,
                      })
                    }
                  >
                    <option value="">任意类型</option>
                    {artifactTypes.map(({ value, label }) => (
                      <option value={value} key={value}>
                        {label}
                      </option>
                    ))}
                  </select>
                </Field>
              )}
              {field.type === 'ARTIFACT' && isInput && (
                <label className="checkbox-row">
                  <input
                    type="checkbox"
                    disabled={disabled}
                    checked={field.selection === 'LATEST_COMPATIBLE'}
                    onChange={(event) => {
                      const selection = event.target.checked ? 'LATEST_COMPATIBLE' : undefined;
                      patch(field.id, { selection, ...(selection && { defaultValue: undefined }) });
                    }}
                  />{' '}
                  自动选择最新兼容产物
                </label>
              )}
              {isInput && allowRuntimeOverride && (
                <label className="checkbox-row">
                  <input
                    type="checkbox"
                    disabled={disabled}
                    checked={field.runtimeOverride !== false}
                    onChange={(event) => patch(field.id, { runtimeOverride: event.target.checked })}
                  />
                  允许运行时修改
                </label>
              )}
              {isInput &&
                !field.selection &&
                [
                  'TEXT',
                  'NUMBER',
                  'BOOLEAN',
                  'PATH',
                  'IMAGE',
                  'REPOSITORY',
                  'GIT_REF',
                  'GIT_FETCH_MODE',
                  'ENVIRONMENT',
                  'ENVIRONMENT_SET',
                  'SERVICE',
                  'TARGETS',
                  'CREDENTIAL',
                  'ARTIFACT',
                ].includes(field.type) && (
                  <GraphFieldValue
                    project={project}
                    field={{ ...field, name: '默认值', required: false }}
                    value={field.defaultValue}
                    disabled={disabled}
                    canManageProjectResources={!disabled && !shared.has(field.type)}
                    change={(defaultValue) => patch(field.id, { defaultValue })}
                  />
                )}
            </div>
            {!disabled && (
              <div className="form-card-actions">
                <DeleteIconButton
                  label={'移除字段 ' + field.name}
                  onClick={() => change(fields.filter(({ id }) => id !== field.id))}
                />
              </div>
            )}
          </div>
        </details>
      ))}
      {!disabled && (
        <div className="graph-field-pair">
          <Field label={isInput ? '添加输入' : '添加输出'}>
            <select
              aria-label={isInput ? '选择输入字段' : '选择输出字段'}
              value={preset}
              onChange={(event) => setPreset(event.target.value)}
            >
              <option value="">选择字段</option>
              <option value="custom">自定义字段</option>
              {standards?.map(({ id, name }) => (
                <option value={id} key={id}>
                  {name}
                </option>
              ))}
            </select>
          </Field>
          <button
            className="button secondary small add-action"
            type="button"
            disabled={!preset}
            onClick={add}
          >
            <Plus size={14} /> 添加{isInput ? '输入' : '输出'}
          </button>
          <GraphFieldCreateActions project={project} types={shared} canManageProjectResources />
        </div>
      )}
    </section>
  );
}

export interface BindingChoice {
  label: string;
  binding: GraphBinding;
  referenceName?: string;
  typeLabel?: string;
  availability?: 'ALWAYS' | 'CONDITIONAL';
  branches?: string[];
}

function bindingKey(binding: GraphBinding): string {
  switch (binding.kind) {
    case 'INPUT':
    case 'CONTEXT':
    case 'NODE_INPUT':
      return JSON.stringify([binding.kind, binding.fieldId]);
    case 'OUTPUT':
      return JSON.stringify([binding.kind, binding.nodeId, binding.fieldId]);
    case 'AS_GIT_REF':
      return JSON.stringify([binding.kind, binding.refKind, bindingKey(binding.source)]);
    case 'PROJECT_VALUE':
      return JSON.stringify([binding.kind, binding.projection, bindingKey(binding.source)]);
    default:
      return binding.kind;
  }
}

function choiceLabel(choice: BindingChoice) {
  return [
    choice.label,
    choice.referenceName,
    choice.typeLabel,
    choice.availability === 'CONDITIONAL'
      ? choice.branches?.length
        ? choice.branches.join('、')
        : '视分支而定'
      : undefined,
  ]
    .filter(Boolean)
    .join(' · ');
}

export function hasMissingGraphBindingSource(
  value: GraphBinding,
  choices: BindingChoice[],
  directSource = false,
): boolean {
  if (value.kind === 'FIRST_AVAILABLE' && !directSource)
    return (
      !value.sources.length ||
      value.sources.some((source) => hasMissingGraphBindingSource(source, choices))
    );
  if (!directSource && ['VALUE', 'ENVIRONMENT_KEY', 'CREDENTIAL'].includes(value.kind))
    return false;
  return !choices.some(({ binding }) => bindingKey(binding) === bindingKey(value));
}

const missingPolicies: Record<GraphMissingPolicy, string> = {
  ERROR: '报错并停止该节点',
  OMIT: '省略该项',
  USE_DEFAULT: '采用字段默认值',
  REPOSITORY_DEFAULT: '采用仓库默认分支',
};

export function GraphBindingField({
  field,
  choices,
  value,
  change,
  project,
  disabled,
  fallback,
  scope,
  environment,
  allowEnvironmentKey,
  canManageProjectResources,
  allowRepositoryDefault,
  directSource,
  nodeDefaults,
  referenceLookup,
  allowFixedValue = true,
}: {
  field: GraphField;
  choices: BindingChoice[];
  value?: GraphBinding;
  change: (value?: GraphBinding) => void;
  project: ProjectDetail;
  disabled?: boolean;
  fallback?: string;
  scope?: FieldScope;
  environment?: boolean;
  allowEnvironmentKey?: boolean;
  canManageProjectResources?: boolean;
  allowRepositoryDefault?: boolean;
  directSource?: boolean;
  nodeDefaults?: boolean;
  referenceLookup?: boolean;
  allowFixedValue?: boolean;
}) {
  const [search, setSearch] = useState('');
  const selected = value ? bindingKey(value) : '';
  const special = ['VALUE', 'FIRST_AVAILABLE', 'ENVIRONMENT_KEY', 'CREDENTIAL'];
  const missingSource = value && hasMissingGraphBindingSource(value, choices, directSource);
  const unavailable = missingSource && (directSource || !special.includes(selected));
  const query = search.trim().toLocaleLowerCase();
  const visible = choices.filter(
    (choice) =>
      !query ||
      bindingKey(choice.binding) === selected ||
      choiceLabel(choice).toLocaleLowerCase().includes(query),
  );
  const policies: GraphMissingPolicy[] = [
    'ERROR',
    ...(!field.required ? ['OMIT' as const] : []),
    ...(field.defaultValue !== undefined ? ['USE_DEFAULT' as const] : []),
    ...(allowRepositoryDefault ? ['REPOSITORY_DEFAULT' as const] : []),
  ];
  const incompatibleMissing = directSource && value?.onMissing && value.onMissing !== 'ERROR';
  const update = (next?: GraphBinding) =>
    change(
      next && value?.onMissing && !directSource ? { ...next, onMissing: value.onMissing } : next,
    );
  return (
    <div className="graph-binding-field" data-graph-field={field.id}>
      {choices.length > 3 && (
        <input
          type="search"
          aria-label={'搜索' + field.name + '的来源'}
          placeholder="按名称或节点、字段 ID 搜索"
          value={search}
          disabled={disabled}
          onChange={(event) => setSearch(event.target.value)}
        />
      )}
      <Field
        label={field.name + (field.required ? '（必需）' : '')}
        hint={missingSource ? '源节点或字段已变化，请重新选择来源。' : fallback}
      >
        <select
          value={selected}
          disabled={disabled}
          onChange={(event) => {
            const next = event.target.value;
            if (next === 'VALUE') update({ kind: 'VALUE', value: field.defaultValue ?? '' });
            else if (next === 'FIRST_AVAILABLE') update({ kind: 'FIRST_AVAILABLE', sources: [] });
            else if (next === 'ENVIRONMENT_KEY') update({ kind: 'ENVIRONMENT_KEY', key: '' });
            else if (next === 'CREDENTIAL') update({ kind: 'CREDENTIAL', credentialId: '' });
            else update(choices.find(({ binding }) => bindingKey(binding) === next)?.binding);
          }}
        >
          <option value="">
            {referenceLookup
              ? '使用默认值或选择明确来源'
              : nodeDefaults
                ? '当前执行流不覆盖'
                : fallback
                  ? '采用默认来源'
                  : '选择数据来源'}
          </option>
          {unavailable && (
            <option value={selected} disabled>
              原有来源不可用
            </option>
          )}
          {visible.map((choice) => (
            <option key={bindingKey(choice.binding)} value={bindingKey(choice.binding)}>
              {choiceLabel(choice)}
            </option>
          ))}
          {(value?.kind === 'VALUE' || (allowFixedValue && acceptsFixedGraphValue(field))) && (
            <option value="VALUE">当前执行流固定值</option>
          )}
          {(environment || allowEnvironmentKey) && (
            <option value="ENVIRONMENT_KEY">入口变量集合中的键</option>
          )}
          {environment && <option value="CREDENTIAL">凭据引用</option>}
          {!directSource && (choices.length > 1 || value?.kind === 'FIRST_AVAILABLE') && (
            <option value="FIRST_AVAILABLE">按分支取第一个可用来源</option>
          )}
        </select>
      </Field>
      {value?.kind === 'VALUE' && (
        <GraphFieldValue
          project={project}
          field={{ ...field, name: '固定值' }}
          value={value.value}
          change={(next) =>
            update(
              next === undefined &&
                [
                  'REPOSITORY',
                  'SERVICE',
                  'ENVIRONMENT',
                  'ENVIRONMENT_SET',
                  'TARGETS',
                  'ARTIFACT',
                  'CREDENTIAL',
                  'GIT_REF',
                  'GIT_FETCH_MODE',
                ].includes(field.type)
                ? undefined
                : { kind: 'VALUE', value: next ?? '' },
            )
          }
          disabled={disabled}
          scope={scope}
          canManageProjectResources={canManageProjectResources}
          repositoryAddress={referenceLookup}
        />
      )}
      {value?.kind === 'ENVIRONMENT_KEY' && (
        <Field label="集合变量键">
          <input
            value={value.key}
            disabled={disabled}
            onChange={(event) => update({ ...value, key: event.target.value })}
          />
        </Field>
      )}
      {value?.kind === 'CREDENTIAL' && (
        <GraphFieldValue
          project={project}
          field={{ ...field, name: '凭据引用', type: 'CREDENTIAL' }}
          value={value.credentialId}
          change={(next) => update({ kind: 'CREDENTIAL', credentialId: stringValue(next) })}
          disabled={disabled}
          canManageProjectResources={canManageProjectResources}
        />
      )}
      {!directSource && value?.kind === 'FIRST_AVAILABLE' && (
        <fieldset disabled={disabled}>
          <legend>候选优先顺序</legend>
          <ol className="graph-binding-source-list">
            {value.sources.map((source, index) => {
              const key = bindingKey(source);
              const choice = choices.find(({ binding }) => bindingKey(binding) === key);
              return (
                <li key={key} className="form-card-with-actions">
                  <span>{choice ? choiceLabel(choice) : '来源已失效'}</span>
                  <div className="form-card-actions">
                    <button
                      type="button"
                      className="button secondary small"
                      disabled={index === 0}
                      onClick={() => {
                        const sources = [...value.sources];
                        [sources[index - 1], sources[index]] = [
                          sources[index]!,
                          sources[index - 1]!,
                        ];
                        update({ ...value, sources });
                      }}
                    >
                      上移
                    </button>
                    <DeleteIconButton
                      label={'移除第 ' + (index + 1) + ' 个候选来源'}
                      onClick={() =>
                        update({ ...value, sources: value.sources.filter((_, i) => i !== index) })
                      }
                    />
                  </div>
                </li>
              );
            })}
          </ol>
          <select
            aria-label="添加后备来源"
            value=""
            onChange={(event) => {
              const source = choices.find(
                ({ binding }) => bindingKey(binding) === event.target.value,
              );
              if (source) update({ ...value, sources: [...value.sources, source.binding] });
            }}
          >
            <option value="">添加后备来源</option>
            {visible
              .filter(
                ({ binding }) =>
                  !value.sources.some((source) => bindingKey(source) === bindingKey(binding)),
              )
              .map((choice) => (
                <option key={bindingKey(choice.binding)} value={bindingKey(choice.binding)}>
                  {choiceLabel(choice)}
                </option>
              ))}
          </select>
        </fieldset>
      )}
      {value && (!directSource || incompatibleMissing) && (
        <Field label="来源缺失时">
          <select
            disabled={disabled}
            value={value.onMissing ?? ''}
            onChange={(event) =>
              change({
                ...value,
                onMissing: (event.target.value || undefined) as GraphMissingPolicy | undefined,
              })
            }
          >
            <option value="">采用端口默认规则</option>
            {value.onMissing && !policies.includes(value.onMissing) && (
              <option value={value.onMissing} disabled>
                原缺值规则不可用
              </option>
            )}
            {policies.map((policy) => (
              <option key={policy} value={policy}>
                {missingPolicies[policy]}
              </option>
            ))}
          </select>
        </Field>
      )}
    </div>
  );
}

export function acceptsFixedGraphValue(field: GraphField) {
  return (
    field.source !== 'CURRENT_RUN' &&
    !['SOURCE', 'WORKSPACE', 'REPORT', 'RELEASE', 'REVIEW', 'VARIABLES'].includes(field.type)
  );
}
