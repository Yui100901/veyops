import { useRef, type ReactNode } from 'react';
import { Plus } from 'lucide-react';
import { DeleteIconButton, ErrorBanner, Field } from '../../components';
import { serviceTypeNames, type Credential, type ServiceLogCollection, type User } from '../../models';
import {
  CreateCredentialButton,
  useCredentialChoices,
} from '../infrastructure/CredentialCreateForm';
import { collectionLocations, locationError, type ServiceNameDraft } from '../service-monitor/monitor-types';
import { ServiceLogSettings, defaultLogCollection } from './ServiceLogSettings';
import { ServerTargetCreateLinks } from '../operations/CompactTargetPicker';
import { artifactKindLabel, type ArtifactKind } from '../delivery/Delivery';
import { graphKey } from '../execution-graph/execution-graph-definition';
import { artifactDefinitionKinds } from './delivery/ArtifactDefinitionPicker';
import { projectResourceIdentifier } from './resource-identifiers';
import './project-initial-resources.css';

type Draft = { draftKey: string };
type InitialAddress = Draft & { name: string; url: string };
type InitialRepository = Draft & {
  name: string;
  cloneUrl: string;
  provider: string;
  credentialId: string;
  description: string;
};
type InitialService = Draft & ServiceNameDraft & {
  slug: string;
  serviceType: string;
  description: string;
  addresses: InitialAddress[];
  logCollection: ServiceLogCollection;
};
type InitialArtifact = Draft & {
  name: string;
  slug: string;
  kind: ArtifactKind;
  relativePath: string;
  description: string;
  serviceKeys: string[];
};
type InitialVariable = Draft & {
  key: string;
  value: string;
  isSecret: boolean;
};
type InitialEnvironmentSet = Draft & {
  name: string;
  description: string;
  variables: InitialVariable[];
};

export type ProjectInitialResourcesValue = {
  repositories: InitialRepository[];
  services: InitialService[];
  artifactDefinitions: InitialArtifact[];
  environmentSets: InitialEnvironmentSet[];
};

export const emptyProjectInitialResources: ProjectInitialResourcesValue = {
  repositories: [],
  services: [],
  artifactDefinitions: [],
  environmentSets: [],
};

const repositoryCredentialKinds = ['GIT_TOKEN', 'GIT_PASSWORD', 'SSH_KEY'] as const;

function acceptsRepositoryCredential(cloneUrl: string, type: string) {
  return cloneUrl.startsWith('git@')
    ? type === 'SSH_KEY'
    : type === 'GIT_TOKEN' || type === 'GIT_PASSWORD';
}

export function projectInitialResourcesPayload(value: ProjectInitialResourcesValue) {
  for (const service of value.services) {
    const issue = locationError(collectionLocations(service.logCollection));
    if (issue) throw new Error('服务「' + service.name + '」的' + issue);
  }
  const serviceSlugs = new Map(value.services.map(({ draftKey, slug }) => [draftKey, slug.trim()]));
  return {
    repositories: value.repositories.map(
      ({ name, cloneUrl, provider, credentialId, description }) => ({
        name: name.trim(),
        cloneUrl: cloneUrl.trim(),
        provider,
        ...(credentialId && { credentialId }),
        description: description.trim(),
      }),
    ),
    services: value.services.map(
      ({ name, slug, description, serviceType, addresses, logCollection }) => ({
        name: name.trim(),
        slug: slug.trim(),
        description: description.trim(),
        serviceType,
        logCollection,
        addresses: addresses.map((address) => ({
          name: address.name.trim(),
          url: address.url.trim(),
        })),
      }),
    ),
    artifactDefinitions: value.artifactDefinitions.map(
      ({ name, slug, kind, relativePath, description, serviceKeys }) => ({
        name: name.trim(),
        slug: slug.trim(),
        kind,
        ...(kind !== 'DOCKER_IMAGE' && { relativePath: relativePath.trim() }),
        description: description.trim(),
        serviceSlugs: serviceKeys.flatMap((key) => {
          const slug = serviceSlugs.get(key);
          return slug ? [slug] : [];
        }),
      }),
    ),
    environmentSets: value.environmentSets.map(({ name, description, variables }) => ({
      name: name.trim(),
      description: description.trim(),
      variables: variables.map(({ key, value, isSecret }) => ({
        key: key.trim(),
        value,
        isSecret,
      })),
    })),
  };
}

function ResourceFields({
  label,
  children,
  open,
}: {
  label: string;
  children: ReactNode;
  open?: boolean;
}) {
  return (
    <details className="initial-resource-section" open={open}>
      <summary>{label}</summary>
      <div className="initial-resource-section-body">{children}</div>
    </details>
  );
}

function DraftRows<T extends Draft>({
  label,
  rows,
  max,
  create,
  change,
  render,
  actions,
}: {
  label: string;
  rows: T[];
  max: number;
  create: () => Omit<T, 'draftKey'>;
  change: (rows: T[]) => void;
  render: (row: T, update: (fields: Partial<Omit<T, 'draftKey'>>) => void) => ReactNode;
  actions?: ReactNode;
}) {
  const container = useRef<HTMLDivElement>(null);
  function append() {
    const draftKey = graphKey('resource');
    change([...rows, { ...create(), draftKey } as T]);
    requestAnimationFrame(() => {
      const item = container.current?.querySelector(`[data-resource-draft="${draftKey}"] input`);
      if (item instanceof HTMLInputElement) item.focus();
    });
  }
  return (
    <div className="initial-resource-rows" ref={container}>
      {rows.map((row, index) => (
        <div
          className="initial-resource-row form-card-with-actions"
          data-resource-draft={row.draftKey}
          key={row.draftKey}
          role="group"
          aria-label={`第 ${index + 1} 个${label}`}
        >
          <div className="initial-resource-fields">
            {render(row, (fields) =>
              change(rows.map((item) => (item === row ? { ...item, ...fields } : item))),
            )}
          </div>
          <div className="form-card-actions">
            <DeleteIconButton
              label={`删除第 ${index + 1} 个${label}`}
              onClick={() => change(rows.filter((item) => item !== row))}
            />
          </div>
        </div>
      ))}
      <div className="heading-actions">
        <button
          type="button"
          className="button secondary small add-action"
          onClick={append}
          disabled={rows.length >= max}
        >
          <Plus size={15} aria-hidden="true" /> 添加{label}
        </button>
        {actions}
      </div>
    </div>
  );
}

export function ProjectInitialResources({
  value,
  onChange,
  user,
  disabled,
}: {
  value: ProjectInitialResourcesValue;
  onChange: (next: ProjectInitialResourcesValue) => void;
  user: User;
  disabled?: boolean;
}) {
  const admin = user.role === 'ADMIN';
  const credentials = useCredentialChoices(admin && value.repositories.length > 0);
  const activeCredentials = credentials.data?.filter(({ status }) => status === 'ACTIVE');
  const availableKinds = value.repositories.length
    ? repositoryCredentialKinds.filter((type) =>
        value.repositories.some(({ cloneUrl }) => acceptsRepositoryCredential(cloneUrl, type)),
      )
    : repositoryCredentialKinds;

  function credentialCreated(item: Credential) {
    credentials.includeCreated(item);
    const unassigned = value.repositories.filter(
      ({ credentialId, cloneUrl }) =>
        !credentialId && acceptsRepositoryCredential(cloneUrl, item.type),
    );
    if (unassigned.length === 1)
      onChange({
        ...value,
        repositories: value.repositories.map((repo) =>
          repo === unassigned[0] ? { ...repo, credentialId: item.id } : repo,
        ),
      });
  }
  return (
    <fieldset
      className="project-initial-resources"
      disabled={disabled}
      onInvalidCapture={(event) => {
        const section = (event.target as Element).closest('details');
        if (section) section.open = true;
      }}
    >
      <legend>
        初始资源 <small>可选</small>
      </legend>
      <ResourceFields label="仓库" open>
        <ErrorBanner error={credentials.error} retry={credentials.reload} />
        <DraftRows
          label="仓库"
          max={20}
          rows={value.repositories}
          create={() => ({
            name: '',
            cloneUrl: '',
            provider: 'CUSTOM',
            credentialId: '',
            description: '',
          })}
          change={(repositories) => onChange({ ...value, repositories })}
          actions={
            admin && (
              <CreateCredentialButton
                types={availableKinds}
                disabled={disabled || credentials.loading}
                onCreated={credentialCreated}
              />
            )
          }
          render={(row, update) => {
            const ssh = row.cloneUrl.startsWith('git@');
            const gitCredentials = activeCredentials?.filter(({ type }) =>
              acceptsRepositoryCredential(row.cloneUrl, type),
            );
            return (
              <>
                <Field label="仓库名称" required>
                  <input
                    value={row.name}
                    maxLength={100}
                    required
                    onChange={(e) => update({ name: e.target.value })}
                  />
                </Field>
                <Field label="Git 仓库地址" required>
                  <input
                    inputMode="url"
                    pattern={String.raw`https?:\/\/.+|git@[A-Za-z0-9_.\-]+:[\w.\/\-]+`}
                    value={row.cloneUrl}
                    maxLength={2048}
                    required
                    placeholder="https://git.example.com/team/app.git"
                    onChange={(e) => {
                      const cloneUrl = e.target.value;
                      update({
                        cloneUrl,
                        ...(cloneUrl.startsWith('git@') !== ssh && { credentialId: '' }),
                      });
                    }}
                  />
                </Field>
                <Field label="托管平台">
                  <select
                    value={row.provider}
                    onChange={(e) => update({ provider: e.target.value })}
                  >
                    <option value="CUSTOM">自建或其他</option>
                    <option value="GITHUB">GitHub</option>
                    <option value="GITLAB">GitLab</option>
                    <option value="GITEA">Gitea</option>
                    <option value="BITBUCKET">Bitbucket</option>
                  </select>
                </Field>
                {admin && (
                  <Field label="Git 认证凭据">
                    <select
                      value={row.credentialId}
                      disabled={credentials.loading}
                      onChange={(e) => update({ credentialId: e.target.value })}
                    >
                      <option value="">公开仓库，无需认证</option>
                      {gitCredentials?.map(({ id, name }) => (
                        <option value={id} key={id}>
                          {name}
                        </option>
                      ))}
                    </select>
                  </Field>
                )}
                <Field label="仓库说明">
                  <input
                    value={row.description}
                    maxLength={2000}
                    onChange={(e) => update({ description: e.target.value })}
                  />
                </Field>
              </>
            );
          }}
        />
      </ResourceFields>
      <ResourceFields label="服务">
        <DraftRows<InitialService>
          label="服务"
          max={20}
          rows={value.services}
          create={() => ({
            name: '',
            slug: '',
            serviceType: 'WEB',
            logCollection: defaultLogCollection,
            description: '',
            addresses: [],
          })}
          change={(services) => onChange({ ...value, services })}
          actions={
            !disabled &&
            value.services.some(({ logCollection }) => collectionLocations(logCollection).length > 0) && (
              <ServerTargetCreateLinks />
            )
          }
          render={(row, update) => (
            <>
              <Field label="服务名称" required>
                <input
                  value={row.name}
                  maxLength={100}
                  required
                  onChange={(e) => update({ name: e.target.value, suggestedBy: undefined })}
                />
              </Field>
              <Field label="服务标识" required>
                <input
                  value={row.slug}
                  maxLength={projectResourceIdentifier.maxLength}
                  pattern={projectResourceIdentifier.pattern}
                  required
                  placeholder="web"
                  onChange={(e) => update({ slug: e.target.value })}
                />
              </Field>
              <Field label="服务类型">
                <select
                  value={row.serviceType}
                  onChange={(e) => update({ serviceType: e.target.value })}
                >
                  {Object.entries(serviceTypeNames).map(([type, label]) => (
                    <option value={type} key={type}>{label}</option>
                  ))}
                </select>
              </Field>
              <Field label="服务说明">
                <input
                  value={row.description}
                  maxLength={2000}
                  onChange={(e) => update({ description: e.target.value })}
                />
              </Field>
              <div className="initial-resource-nested">
                <ServiceLogSettings
                  value={row.logCollection}
                  showCreateActions={false}
                  serviceName={row}
                  onChange={(logCollection, suggestion) => update({ logCollection, ...suggestion })}
                />
              </div>
              <div className="initial-resource-nested">
                <DraftRows
                  label="访问地址"
                  max={100}
                  rows={row.addresses}
                  create={() => ({ name: '', url: '' })}
                  change={(addresses) => update({ addresses })}
                  render={(address, setAddress) => (
                    <>
                      <Field label="地址名称" required>
                        <input
                          value={address.name}
                          maxLength={100}
                          required
                          onChange={(e) => setAddress({ name: e.target.value })}
                        />
                      </Field>
                      <Field label="访问 URL" required>
                        <input
                          type="url"
                          pattern="https?://.+"
                          value={address.url}
                          maxLength={2048}
                          required
                          placeholder="https://app.example.com/"
                          onChange={(e) => setAddress({ url: e.target.value })}
                        />
                      </Field>
                    </>
                  )}
                />
              </div>
            </>
          )}
        />
      </ResourceFields>
      <ResourceFields label="产物">
        <DraftRows<InitialArtifact>
          label="产物"
          max={20}
          rows={value.artifactDefinitions}
          create={() => ({
            name: '',
            slug: '',
            kind: 'DIRECTORY',
            relativePath: '.',
            description: '',
            serviceKeys: [],
          })}
          change={(artifactDefinitions) => onChange({ ...value, artifactDefinitions })}
          render={(row, update) => (
            <>
              <Field label="产物名称" required>
                <input
                  value={row.name}
                  maxLength={255}
                  required
                  onChange={(e) => update({ name: e.target.value })}
                />
              </Field>
              <Field label="产物标识" required>
                <input
                  value={row.slug}
                  maxLength={255}
                  required
                  placeholder={row.kind === 'DOCKER_IMAGE' ? 'team/app' : 'frontend-dist'}
                  onChange={(e) => update({ slug: e.target.value })}
                />
              </Field>
              <Field label="产物类型">
                <select
                  value={row.kind}
                  onChange={(e) => {
                    const kind = e.target.value as ArtifactKind;
                    update({ kind, relativePath: kind === 'DIRECTORY' ? '.' : '' });
                  }}
                >
                  {artifactDefinitionKinds.map((kind) => (
                    <option key={kind} value={kind}>
                      {artifactKindLabel(kind)}
                    </option>
                  ))}
                </select>
              </Field>
              {row.kind !== 'DOCKER_IMAGE' && (
                <Field label="相对路径" required>
                  <input
                    value={row.relativePath}
                    maxLength={1024}
                    required
                    placeholder={row.kind === 'FILE' ? 'dist/app.js' : 'dist'}
                    onChange={(e) => update({ relativePath: e.target.value })}
                  />
                </Field>
              )}
              <Field label="产物说明">
                <input
                  value={row.description}
                  maxLength={1000}
                  onChange={(e) => update({ description: e.target.value })}
                />
              </Field>
              {value.services.length > 0 && (
                <fieldset className="initial-resource-nested initial-artifact-services">
                  <legend>关联服务</legend>
                  {value.services.map((service, index) => (
                    <label className="checkbox-row" key={service.draftKey}>
                      <input
                        type="checkbox"
                        checked={row.serviceKeys.includes(service.draftKey)}
                        onChange={(e) =>
                          update({
                            serviceKeys: e.target.checked
                              ? [...row.serviceKeys, service.draftKey]
                              : row.serviceKeys.filter((key) => key !== service.draftKey),
                          })
                        }
                      />
                      {service.name.trim() || service.slug.trim() || `第 ${index + 1} 个服务`}
                    </label>
                  ))}
                </fieldset>
              )}
            </>
          )}
        />
      </ResourceFields>
      <ResourceFields label="变量集合">
        <DraftRows
          label="变量集合"
          max={20}
          rows={value.environmentSets}
          create={() => ({ name: '', description: '', variables: [] })}
          change={(environmentSets) => onChange({ ...value, environmentSets })}
          render={(row, update) => (
            <>
              <Field label="集合名称" required>
                <input
                  value={row.name}
                  maxLength={100}
                  required
                  onChange={(e) => update({ name: e.target.value })}
                />
              </Field>
              <Field label="集合说明">
                <input
                  value={row.description}
                  maxLength={2000}
                  onChange={(e) => update({ description: e.target.value })}
                />
              </Field>
              <div className="initial-resource-nested">
                <DraftRows
                  label="变量"
                  max={100}
                  rows={row.variables}
                  create={() => ({ key: '', value: '', isSecret: false })}
                  change={(variables) => update({ variables })}
                  render={(variable, setVariable) => (
                    <>
                      <Field label="变量名" required>
                        <input
                          value={variable.key}
                          maxLength={128}
                          pattern="[A-Za-z_][A-Za-z0-9_]*"
                          required
                          placeholder="APP_MODE"
                          onChange={(e) => setVariable({ key: e.target.value })}
                        />
                      </Field>
                      <Field label="变量值">
                        <input
                          type={variable.isSecret ? 'password' : 'text'}
                          autoComplete="off"
                          value={variable.value}
                          maxLength={65536}
                          onChange={(e) => setVariable({ value: e.target.value })}
                        />
                      </Field>
                      <label className="checkbox-row">
                        <input
                          type="checkbox"
                          checked={variable.isSecret}
                          onChange={(e) => setVariable({ isSecret: e.target.checked })}
                        />
                        敏感变量
                      </label>
                    </>
                  )}
                />
              </div>
            </>
          )}
        />
      </ResourceFields>
    </fieldset>
  );
}
