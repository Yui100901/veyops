import { useEffect, useRef, useState } from 'react';
import { Plus } from 'lucide-react';
import { api, message, post, useResource } from '../../../api';
import { ErrorBanner, Field } from '../../../components';
import type { ProjectDetail } from '../../../models';
import { artifactKindLabel, type ArtifactKind } from '../../delivery/Delivery';
import './artifact-definitions.css';

export interface ArtifactDefinition {
  id: string;
  projectId: string;
  name: string;
  slug: string;
  environmentVariable: string;
  qualifiedIdentifier: string;
  kind: ArtifactKind;
  relativePath?: string | null;
  description?: string | null;
  serviceIds: string[];
  createdAt: number;
  updatedAt: number;
}

export const artifactDefinitionKinds: readonly ArtifactKind[] = [
  'FILE',
  'DIRECTORY',
  'DOCKER_IMAGE',
];

const changed = 'veyops:artifact-definitions-changed';
const artifactSlug = /^[a-z0-9][a-z0-9._-]{0,254}$/;
const definitionPath = (projectId: string) =>
  '/projects/' + encodeURIComponent(projectId) + '/artifact-definitions';

export function notifyProjectArtifactDefinitionsChanged(projectId: string) {
  window.dispatchEvent(new CustomEvent(changed, { detail: projectId }));
}

export function useProjectArtifactDefinitions(projectId: string, enabled = true) {
  const path = enabled ? definitionPath(projectId) : null;
  const definitions = useResource<ArtifactDefinition[]>(path);
  const { reload } = definitions;
  useEffect(() => {
    if (!path) return;
    const update = (event: Event) => {
      if ((event as CustomEvent<string>).detail === projectId) void reload();
    };
    window.addEventListener(changed, update);
    return () => window.removeEventListener(changed, update);
  }, [path, projectId, reload]);
  return definitions;
}

export function artifactDefinitionAvailableForService(
  definition: ArtifactDefinition,
  serviceId?: string | null,
) {
  return !serviceId || !definition.serviceIds.length || definition.serviceIds.includes(serviceId);
}

export function artifactDefinitionLabel({ name, slug }: Pick<ArtifactDefinition, 'name' | 'slug'>) {
  return slug && name !== slug ? `${name} · ${slug}` : name;
}

export function ArtifactDefinitionForm({
  project,
  definition,
  kinds = artifactDefinitionKinds,
  defaultKind,
  composeOnly,
  standalone = false,
  onBusyChange,
  onSaved,
  onCancel,
}: {
  project: ProjectDetail;
  definition?: ArtifactDefinition;
  kinds?: readonly ArtifactKind[];
  defaultKind?: ArtifactKind;
  composeOnly?: boolean;
  standalone?: boolean;
  onBusyChange?: (busy: boolean) => void;
  onSaved: (definition: ArtifactDefinition) => void;
  onCancel: () => void;
}) {
  const [name, setName] = useState(definition?.name ?? '');
  const [slug, setSlug] = useState(definition?.slug ?? '');
  const slugEdited = useRef(Boolean(definition));
  const slugInput = useRef<HTMLInputElement>(null);
  const [kind, setKind] = useState(
    definition?.kind ?? (defaultKind && kinds.includes(defaultKind) ? defaultKind : kinds[0]!),
  );
  const [description, setDescription] = useState(definition?.description ?? '');
  const [relativePath, setRelativePath] = useState(
    definition?.relativePath ?? (kind === 'DIRECTORY' ? '.' : ''),
  );
  const [error, setError] = useState('');
  const [busy, setBusy] = useState(false);
  const saving = useRef(false);
  const firstInput = useRef<HTMLInputElement>(null);
  useEffect(() => firstInput.current?.focus(), []);
  const path = definitionPath(project.id);
  async function save() {
    if (saving.current) return;
    if (!name.trim()) {
      setError('请输入产物名称。');
      firstInput.current?.focus();
      return;
    }
    if (!definition && !kinds.includes(kind)) {
      setError('请选择产物类型。');
      return;
    }
    const identifier = slug.trim().toLowerCase();
    if (
      !definition &&
      (!identifier || (kind !== 'DOCKER_IMAGE' && !artifactSlug.test(identifier)))
    ) {
      setError(
        kind === 'DOCKER_IMAGE'
          ? '请填写镜像产物标识，例如 team/app。'
          : '产物标识以小写英文字母或数字开头，可包含小写英文字母、数字、点、短横线和下划线。',
      );
      slugInput.current?.focus();
      return;
    }
    const source = relativePath.trim();
    if (kind !== 'DOCKER_IMAGE' && !source) {
      setError('请输入相对于执行目录的产物路径。');
      return;
    }
    if (composeOnly && !/\.ya?ml$/i.test(source)) {
      setError('Compose 文件路径必须以 .yml 或 .yaml 结尾。');
      return;
    }
    saving.current = true;
    setBusy(true);
    onBusyChange?.(true);
    setError('');
    try {
      const body = {
        name: name.trim(),
        description: description.trim(),
        ...(kind !== 'DOCKER_IMAGE' && { relativePath: source }),
      };
      const result = definition
        ? await api<ArtifactDefinition>(path + '/' + encodeURIComponent(definition.id), {
            method: 'PATCH',
            body: JSON.stringify(body),
          })
        : await post<ArtifactDefinition>(path, { ...body, slug: identifier, kind });
      notifyProjectArtifactDefinitionsChanged(project.id);
      onSaved(result);
    } catch (cause) {
      setError(message(cause));
    } finally {
      saving.current = false;
      setBusy(false);
      onBusyChange?.(false);
    }
  }

  return (
    <fieldset
      className={
        standalone
          ? 'artifact-definition-form artifact-definition-page-form'
          : 'artifact-definition-form'
      }
      disabled={busy}
      aria-label={standalone ? '产物配置' : undefined}
    >
      {!standalone && <legend>{definition ? '编辑产物' : '新建产物'}</legend>}
      <div className="artifact-definition-fields">
        <Field label="显示名称" required>
          <input
            ref={firstInput}
            value={name}
            maxLength={255}
            onChange={(event) => {
              const value = event.target.value;
              setName(value);
              if (!slugEdited.current) {
                const guess = value.trim().toLowerCase().replace(/\s+/g, '-');
                setSlug(/^[a-z0-9]+(?:-[a-z0-9]+)*$/.test(guess) ? guess : '');
              }
            }}
            onKeyDown={(event) => {
              if (event.key === 'Enter' && !event.nativeEvent.isComposing) {
                event.preventDefault();
                void save();
              }
            }}
          />
        </Field>
        <Field
          label="标识"
          required
          hint={
            kind === 'DOCKER_IMAGE'
              ? '项目内唯一，创建后固定。使用镜像仓库名，例如 team/app。'
              : '项目内唯一，创建后固定。可使用英文小写字母、数字、点、短横线和下划线。'
          }
        >
          <input
            ref={slugInput}
            value={slug}
            readOnly={Boolean(definition)}
            maxLength={255}
            placeholder={kind === 'DOCKER_IMAGE' ? 'team/app' : 'frontend-dist'}
            autoCapitalize="none"
            spellCheck={false}
            onChange={(event) => {
              slugEdited.current = true;
              setSlug(event.target.value);
            }}
          />
        </Field>
        <Field label="类型">
          <select
            value={kind}
            disabled={Boolean(definition) || kinds.length === 1}
            onChange={(event) => {
              const next = event.target.value as ArtifactKind;
              setKind(next);
              setRelativePath(next === 'DIRECTORY' ? '.' : '');
            }}
          >
            {(definition ? [definition.kind] : kinds).map((value) => (
              <option value={value} key={value}>
                {artifactKindLabel(value)}
              </option>
            ))}
          </select>
        </Field>
      </div>
      {kind !== 'DOCKER_IMAGE' && (
        <Field
          label="相对路径"
          required
          hint={
            kind === 'DIRECTORY'
              ? '相对于本次执行目录，例如 ./frontend/dist。填 . 会完整归档工作区，包括隐藏文件、Git 元数据和环境配置。'
              : '相对于本次执行目录，例如 ./docker-compose.yml。'
          }
        >
          <input
            value={relativePath}
            maxLength={1024}
            placeholder={kind === 'DIRECTORY' ? '.' : './docker-compose.yml'}
            onChange={(event) => setRelativePath(event.target.value)}
          />
        </Field>
      )}
      <Field label="说明">
        <input
          value={description}
          maxLength={1000}
          onChange={(event) => setDescription(event.target.value)}
        />
      </Field>
      <ErrorBanner error={error} />
      <div className="workbench-actions">
        <button className="button primary small" type="button" onClick={() => void save()}>
          {busy ? '保存中…' : definition ? '保存产物' : '创建产物'}
        </button>
        <button className="button secondary small" type="button" onClick={onCancel}>
          取消
        </button>
      </div>
    </fieldset>
  );
}

export function ArtifactDefinitionPicker({
  project,
  label,
  value,
  onChange,
  kinds = artifactDefinitionKinds,
  serviceId,
  availableIds,
  excludedIds,
  composeOnly,
  defaultKind,
  canCreate,
  disabled,
  required,
  fieldId,
  showEnvironmentVariable,
  placeholder = '请选择产物',
}: {
  project: ProjectDetail;
  label: string;
  value?: string;
  onChange: (definition: ArtifactDefinition | undefined) => void;
  kinds?: readonly ArtifactKind[];
  serviceId?: string;
  availableIds?: readonly string[];
  excludedIds?: readonly string[];
  composeOnly?: boolean;
  defaultKind?: ArtifactKind;
  canCreate?: boolean;
  disabled?: boolean;
  required?: boolean;
  fieldId?: string;
  showEnvironmentVariable?: boolean;
  placeholder?: string;
}) {
  const definitions = useProjectArtifactDefinitions(project.id);
  const [creating, setCreating] = useState(false);
  const [recent, setRecent] = useState<ArtifactDefinition>();
  const catalog = definitions.data ?? [];
  const options = (
    recent && !catalog.some(({ id }) => id === recent.id) ? [...catalog, recent] : catalog
  ).filter(
    (item) =>
      kinds.includes(item.kind) &&
      (!availableIds || availableIds.includes(item.id)) &&
      !excludedIds?.includes(item.id) &&
      (!composeOnly || /\.ya?ml$/i.test(item.relativePath ?? '')) &&
      artifactDefinitionAvailableForService(item, serviceId),
  );
  const environmentVariable = showEnvironmentVariable
    ? options.find(({ id }) => id === value)?.environmentVariable
    : undefined;
  return (
    <div className="artifact-definition-picker">
      <div className="artifact-definition-picker-field">
        <Field label={label} required={required}>
          <select
            data-graph-node-field={fieldId}
            value={value ?? ''}
            disabled={disabled || definitions.loading}
            required={required}
            onChange={(event) => onChange(options.find(({ id }) => id === event.target.value))}
          >
            <option value="">{placeholder}</option>
            {value && !options.some(({ id }) => id === value) && (
              <option value={value} disabled>
                {definitions.loading ? '加载产物…' : '已配置产物不可用'}
              </option>
            )}
            {options.map((item) => (
              <option key={item.id} value={item.id}>
                {artifactDefinitionLabel(item)} ·{' '}
                {item.relativePath ?? artifactKindLabel(item.kind)}
              </option>
            ))}
          </select>
        </Field>
        {canCreate && !project.archived && !creating && (
          <button
            type="button"
            className="button secondary small add-action"
            disabled={disabled}
            onClick={() => setCreating(true)}
          >
            <Plus size={15} aria-hidden="true" /> 新建产物
          </button>
        )}
      </div>
      {environmentVariable && (
        <p className="field-note artifact-definition-variable">
          命令引用 <code>{'$' + environmentVariable}</code>
        </p>
      )}
      {creating && !disabled && (
        <ArtifactDefinitionForm
          project={project}
          kinds={kinds}
          defaultKind={defaultKind}
          composeOnly={composeOnly}
          onCancel={() => setCreating(false)}
          onSaved={(item) => {
            setRecent(item);
            setCreating(false);
            onChange(item);
          }}
        />
      )}
      <ErrorBanner error={definitions.error} retry={definitions.reload} />
    </div>
  );
}
