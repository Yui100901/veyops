import { useEffect, useId, useRef, useState, type FormEvent } from 'react';
import { ArrowDown, ArrowUp, Plus, WandSparkles } from 'lucide-react';
import { ApiError, api, message, post } from '../../api';
import { DeleteIconButton, ErrorBanner, Field, Form, Modal } from '../../components';
import { InlineEditor } from '../../InlineEditor';
import { serviceTypeNames, type Service, type ServiceAddressBinding } from '../../models';
import { BatchTargetPicker, useBatchTargetResources } from '../operations/CompactTargetPicker';
import { AddressActions, ProjectAccessLinks, projectAccessUrl } from './ProjectAccessLinks';
import type { AddressProbeSummary } from './address-probe-data';
import { artifactKindLabel } from '../delivery/Delivery';
import { deliveryPath } from '../delivery/delivery-route';
import { ResourceCreateLink } from '../../ResourceCreateLink';
import {
  artifactDefinitionLabel,
  notifyProjectArtifactDefinitionsChanged,
  useProjectArtifactDefinitions,
} from './delivery/ArtifactDefinitionPicker';
import { projectResourceIdentifier } from './resource-identifiers';
import { generateServiceAddresses } from './service-address-generation';
import { collectionLocations, locationError, type ServiceNameDraft } from '../service-monitor/monitor-types';
import { ServiceLogSettings, defaultLogCollection } from './ServiceLogSettings';

type AddressDraft = {
  id?: string;
  key: string;
  name: string;
  url: string;
  binding?: ServiceAddressBinding;
  probe?: AddressProbeSummary | null;
};
type AddressField = 'name' | 'url' | 'id' | 'binding';
type AddressErrors = Record<string, Partial<Record<AddressField, string>>>;
const maxAddresses = 100;

function fieldErrors(details: Record<string, unknown> | undefined, rows: AddressDraft[]) {
  const errors: AddressErrors = {};
  if (!Array.isArray(details?.fieldErrors)) return errors;
  for (const issue of details.fieldErrors) {
    const path = issue?.path;
    if (!Array.isArray(path) || path[0] !== 'addresses' || !Number.isInteger(path[1])) continue;
    const field = path[2];
    if (field !== 'name' && field !== 'url' && field !== 'id' && field !== 'binding') continue;
    const row = rows[path[1]];
    if (row && typeof issue.message === 'string') {
      errors[row.key] = { ...errors[row.key], [field as AddressField]: issue.message };
    }
  }
  return errors;
}

function focusAddressInput(element: HTMLElement | null, key: string, field: 'name' | 'url') {
  element
    ?.querySelector<HTMLInputElement>(`[data-address-row="${key}"] [data-address-field="${field}"]`)
    ?.focus();
}

function focusAddress(form: HTMLFormElement, errors: AddressErrors) {
  const first = Object.entries(errors)[0];
  if (!first) return;
  const [key, fields] = first;
  focusAddressInput(form, key, fields.name || fields.id ? 'name' : 'url');
}

export function ProjectServiceEditor({
  projectId,
  service,
  modal = false,
  focusArtifactAssociations = false,
  onClose,
  onSaved,
}: {
  projectId: string;
  service?: Service;
  modal?: boolean;
  focusArtifactAssociations?: boolean;
  onClose: () => void;
  onSaved: (service: Service) => void | Promise<void>;
}) {
  const nextRow = useRef(0);
  const [serviceName, setServiceName] = useState<ServiceNameDraft>({ name: service?.name ?? '' });
  const [rows, setRows] = useState<AddressDraft[]>(() =>
    (service?.addresses ?? []).map((address) => ({ ...address, key: address.id })),
  );
  const [revision, setRevision] = useState(service?.revision);
  const [logCollection, setLogCollection] = useState(
    service?.logCollection ?? defaultLogCollection,
  );
  const [latest, setLatest] = useState<Service>();
  const [conflict, setConflict] = useState<number>();
  const [busy, setBusy] = useState(false);
  const [generating, setGenerating] = useState(false);
  const [showGenerator, setShowGenerator] = useState(false);
  const [serverIds, setServerIds] = useState<string[]>([]);
  const [protocol, setProtocol] = useState<'http' | 'https'>('http');
  const [accessPort, setAccessPort] = useState('80');
  const [generationError, setGenerationError] = useState('');
  const [generationNotice, setGenerationNotice] = useState('');
  const [error, setError] = useState('');
  const [errors, setErrors] = useState<AddressErrors>({});
  const [artifactSelection, setArtifactSelection] = useState<string[]>();
  const artifactFieldset = useRef<HTMLFieldSetElement>(null);
  const addressFieldset = useRef<HTMLFieldSetElement>(null);
  const artifactDefinitions = useProjectArtifactDefinitions(projectId);
  const initialArtifactIds = service
    ? (artifactDefinitions.data ?? [])
        .filter(({ serviceIds }) => serviceIds.includes(service.id))
        .map(({ id }) => id)
    : [];
  const selectedArtifactIds = artifactSelection ?? initialArtifactIds;
  const changedArtifacts =
    artifactSelection !== undefined &&
    (artifactSelection.length !== initialArtifactIds.length ||
      initialArtifactIds.some((id) => !artifactSelection.includes(id)));
  const generatorId = useId();
  const targets = useBatchTargetResources(showGenerator);
  const locked = busy || generating;
  const addressesFull = rows.length >= maxAddresses;
  const path = `/projects/${projectId}/services`;
  const itemPath = service ? `${path}/${service.id}` : undefined;

  useEffect(() => {
    if (focusArtifactAssociations) artifactFieldset.current?.focus();
  }, [focusArtifactAssociations]);

  async function readLatest() {
    if (!itemPath || locked) return;
    setBusy(true);
    setError('');
    try {
      setLatest(await api<Service>(itemPath));
    } catch (cause) {
      setError(message(cause));
    } finally {
      setBusy(false);
    }
  }

  function move(index: number, offset: -1 | 1) {
    setRows((current) => {
      const next = [...current];
      [next[index], next[index + offset]] = [next[index + offset], next[index]];
      return next;
    });
  }

  function change(key: string, field: 'name' | 'url', value: string) {
    setRows((current) =>
      current.map((row) =>
        row.key === key
          ? { ...row, [field]: value, ...(field === 'url' && { binding: undefined }) }
          : row,
      ),
    );
    setErrors((current) => ({
      ...current,
      [key]: {
        ...current[key],
        [field]: undefined,
        ...(field === 'url' && { binding: undefined }),
      },
    }));
  }

  async function generate() {
    if (locked || !serverIds.length || addressesFull) return;
    setGenerationNotice('');
    setGenerationError('');
    const port = Number(accessPort);
    if (!/^\d{1,5}$/.test(accessPort) || port < 1 || port > 65535) {
      setGenerationError('请输入 1 到 65535 之间的访问端口。');
      return;
    }
    setGenerating(true);
    try {
      const generated = await generateServiceAddresses(projectId, serverIds, protocol, port);
      const urls = new Set(rows.map(({ url }) => projectAccessUrl(url)));
      const added = generated.filter(({ url }) => {
        const normalized = projectAccessUrl(url);
        if (!normalized || urls.has(normalized)) return false;
        urls.add(normalized);
        return true;
      });
      if (rows.length + added.length > maxAddresses) {
        setGenerationError(`最多可保存 ${maxAddresses} 条访问地址，请减少本次选择的服务器。`);
        return;
      }
      if (!added.length) {
        setGenerationNotice('这些地址已在列表中。');
        return;
      }
      const newRows = added.map(({ name, url }) => ({
        name,
        url,
        key: `new-${nextRow.current++}`,
      }));
      setRows((current) => [...current, ...newRows]);
      setShowGenerator(false);
      setGenerationNotice(`已加入 ${added.length} 条访问地址。`);
      window.requestAnimationFrame(() =>
        focusAddressInput(addressFieldset.current, newRows[0]!.key, 'url'),
      );
    } catch (cause) {
      setGenerationError(message(cause));
    } finally {
      setGenerating(false);
    }
  }

  async function save(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (modal) event.stopPropagation();
    if (locked || conflict !== undefined) return;
    const element = event.currentTarget;
    const form = new FormData(element);
    const value = (key: string) => String(form.get(key) ?? '').trim();
    const fields = {
      name: value('name'),
      slug: value('slug'),
      serviceType: value('serviceType'),
      description: value('description'),
    };
    const addresses = rows.map(({ id, name, url, binding }) => ({
      id,
      name: name.trim(),
      url: url.trim(),
      binding,
    }));
    const invalid = Object.fromEntries(
      addresses.flatMap(({ name, url, binding }, index) => {
        const issues = {
          ...(!name && { name: '请输入地址名称。' }),
          ...(!binding && !projectAccessUrl(url) && { url: '请输入不含登录凭据的 HTTP(S) 地址。' }),
        };
        return Object.keys(issues).length ? [[rows[index].key, issues]] : [];
      }),
    );
    setErrors(invalid);
    setError('');
    if (Object.keys(invalid).length) {
      focusAddress(element, invalid);
      return;
    }
    const invalidLocation = locationError(collectionLocations(logCollection));
    if (invalidLocation) {
      setError(invalidLocation);
      return;
    }
    setBusy(true);
    try {
      const modified = service
        ? Object.fromEntries(
            Object.entries(fields).filter(
              ([key, val]) => val !== (service[key as keyof typeof fields] ?? ''),
            ),
          )
        : fields;
      const initialAddresses = service?.addresses ?? [];
      const changedAddresses =
        addresses.length !== initialAddresses.length ||
        addresses.some((row, index) => {
          const initial = initialAddresses[index];
          return (
            row.id !== initial.id ||
            row.name !== initial.name ||
            row.url !== initial.url ||
            JSON.stringify(row.binding) !== JSON.stringify(initial.binding)
          );
        });
      const artifactFields = changedArtifacts ? { artifactDefinitionIds: artifactSelection } : {};
      const saved = itemPath
        ? await api<Service>(itemPath, {
            method: 'PATCH',
            body: JSON.stringify({
              ...modified,
              expectedRevision: revision,
              ...(changedAddresses && { addresses }),
              ...artifactFields,
              ...(logCollection !== service?.logCollection && { logCollection }),
            }),
          })
        : await post<Service>(path, { ...fields, addresses, ...artifactFields, logCollection });
      if (changedArtifacts) notifyProjectArtifactDefinitionsChanged(projectId);
      await onSaved(saved);
    } catch (cause) {
      setError(message(cause));
      if (cause instanceof ApiError) {
        const serverErrors = fieldErrors(cause.details, rows);
        setErrors(serverErrors);
        focusAddress(element, serverErrors);
        const current = cause.details?.currentRevision;
        if (cause.status === 409 && typeof current === 'number') {
          setConflict(current);
          setLatest(undefined);
        }
      }
    } finally {
      setBusy(false);
    }
  }

  const Editor = modal ? Modal : InlineEditor;
  const close = () => {
    if (!locked) onClose();
  };
  return (
    <Editor
      title={service ? '编辑服务' : '添加服务'}
      onClose={close}
      wide
      {...(!modal && { busy: locked })}
    >
      <Form
        onSubmit={save}
        busy={locked}
        error={error}
        onCancel={close}
        submitDisabled={conflict !== undefined}
      >
        <div className="form-grid">
          <Field label="名称" required>
            <input
              name="name"
              required
              autoFocus={!focusArtifactAssociations}
              value={serviceName.name}
              onChange={(e) => setServiceName({ name: e.target.value })}
              maxLength={100}
            />
          </Field>
          <Field label="标识" required hint={projectResourceIdentifier.hint}>
            <input
              name="slug"
              required
              defaultValue={service?.slug}
              maxLength={projectResourceIdentifier.maxLength}
              pattern={projectResourceIdentifier.pattern}
              placeholder="web"
            />
          </Field>
          <Field label="服务类型">
            <select name="serviceType" defaultValue={service?.serviceType ?? 'API'}>
              {Object.entries(serviceTypeNames).map(([type, label]) => (
                <option value={type} key={type}>{label}</option>
              ))}
            </select>
          </Field>
        </div>
        <Field label="说明">
          <textarea
            name="description"
            defaultValue={service?.description}
            maxLength={2000}
            rows={2}
          />
        </Field>
        <ServiceLogSettings
          value={logCollection}
          runtimeName={service?.runtimeName}
          serviceName={serviceName}
          onChange={(next, suggestion) => {
            setLogCollection(next);
            if (suggestion) setServiceName(suggestion);
          }}
          disabled={locked}
        />
        <fieldset
          className="service-artifact-association"
          ref={artifactFieldset}
          tabIndex={-1}
          disabled={busy}
        >
          <legend>关联产物</legend>
          {artifactDefinitions.loading ? (
            <span className="field-note" role="status">
              正在加载项目产物…
            </span>
          ) : artifactDefinitions.error ? (
            <>
              <ErrorBanner error={artifactDefinitions.error} />
              <button
                type="button"
                className="button secondary small"
                onClick={() => void artifactDefinitions.reload()}
              >
                重新加载产物
              </button>
            </>
          ) : artifactDefinitions.data?.length ? (
            <div className="service-artifact-options">
              {artifactDefinitions.data.map((definition) => (
                <label className="service-artifact-option" key={definition.id}>
                  <input
                    type="checkbox"
                    checked={selectedArtifactIds.includes(definition.id)}
                    onChange={(event) =>
                      setArtifactSelection(
                        event.target.checked
                          ? [...selectedArtifactIds, definition.id]
                          : selectedArtifactIds.filter((id) => id !== definition.id),
                      )
                    }
                  />
                  <span>{artifactDefinitionLabel(definition)}</span>
                  <span className="tag">{artifactKindLabel(definition.kind)}</span>
                </label>
              ))}
            </div>
          ) : (
            <span className="field-note">项目暂无产物。</span>
          )}
          {!locked && (
            <ResourceCreateLink
              href={'#' + deliveryPath(projectId, 'artifacts', { artifactForm: 'new' })}
              onReturn={artifactDefinitions.reload}
            >
              新建产物
            </ResourceCreateLink>
          )}
        </fieldset>
        <fieldset className="service-address-editor" ref={addressFieldset} disabled={locked}>
          <legend>访问地址</legend>
          <div className="heading-actions">
            <button
              type="button"
              className="button secondary small add-action"
              disabled={addressesFull}
              onClick={() => {
                const key = `new-${nextRow.current++}`;
                setRows((current) => [...current, { key, name: '', url: '' }]);
                setGenerationNotice('');
                window.requestAnimationFrame(() =>
                  focusAddressInput(addressFieldset.current, key, 'name'),
                );
              }}
            >
              <Plus size={16} aria-hidden="true" /> 手动添加地址
            </button>
            <button
              type="button"
              className="button secondary small"
              disabled={addressesFull}
              aria-expanded={showGenerator}
              aria-controls={showGenerator ? generatorId : undefined}
              onClick={() => {
                setShowGenerator((open) => !open);
                setGenerationError('');
                setGenerationNotice('');
              }}
            >
              <WandSparkles size={16} aria-hidden="true" /> 按服务器生成
            </button>
          </div>
          {showGenerator && (
            <div id={generatorId} className="service-address-generator">
              <div className="service-address-generator-fields">
                <BatchTargetPicker
                  label="选择服务器"
                  resources={targets}
                  selection={{ serverIds }}
                  onChange={({ serverIds = [] }) => setServerIds(serverIds)}
                  disabled={locked}
                  maxServers={maxAddresses}
                  fixedServers
                />
                <Field label="协议">
                  <select
                    value={protocol}
                    onChange={(event) => {
                      const next = event.target.value === 'https' ? 'https' : 'http';
                      if (accessPort === (protocol === 'https' ? '443' : '80'))
                        setAccessPort(next === 'https' ? '443' : '80');
                      setProtocol(next);
                    }}
                  >
                    <option value="http">HTTP</option>
                    <option value="https">HTTPS</option>
                  </select>
                </Field>
                <Field label="访问端口">
                  <input
                    value={accessPort}
                    inputMode="numeric"
                    maxLength={5}
                    onChange={(event) => setAccessPort(event.target.value)}
                    onKeyDown={(event) => {
                      if (event.key === 'Enter') {
                        event.preventDefault();
                        void generate();
                      }
                    }}
                  />
                </Field>
              </div>
              <ErrorBanner error={generationError} />
              <button
                type="button"
                className="button primary small"
                disabled={!serverIds.length || addressesFull}
                onClick={() => void generate()}
              >
                {generating ? '正在生成…' : '生成并加入列表'}
              </button>
            </div>
          )}
          {generationNotice && (
            <p className="field-note" role="status">
              {generationNotice}
            </p>
          )}
          {addressesFull && <p className="field-note">最多可保存 {maxAddresses} 条访问地址。</p>}
          {!rows.length && <p className="muted">暂无访问地址</p>}
          {rows.some(row => !row.id) && <p className="field-note">新地址保存后可设置周期探测。</p>}
          {rows.map((row, index) => {
            const urlError = errors[row.key]?.url || errors[row.key]?.binding;
            const savedAddress = row.id && service?.addresses.find((address) => address.id === row.id);
            return (
              <div
                key={row.key}
                className="service-address-editor-row form-card-with-actions"
                data-address-row={row.key}
                role="group"
                aria-label={`第 ${index + 1} 条地址`}
              >
                <div className="service-address-content">
                  <Field label="地址名称">
                    <input
                      value={row.name}
                      data-address-field="name"
                      maxLength={100}
                      onChange={(event) => change(row.key, 'name', event.target.value)}
                      aria-invalid={Boolean(errors[row.key]?.name)}
                    />
                    {errors[row.key]?.name && (
                      <small className="error-text" role="alert">
                        {errors[row.key].name}
                      </small>
                    )}
                  </Field>
                  <Field label="访问 URL">
                    <input
                      value={row.url}
                      data-address-field="url"
                      maxLength={2048}
                      inputMode="url"
                      onChange={(event) => change(row.key, 'url', event.target.value)}
                      aria-invalid={Boolean(urlError)}
                    />
                    {urlError && (
                      <small className="error-text" role="alert">
                        {urlError}
                      </small>
                    )}
                  </Field>
                  {savedAddress && (
                    <AddressActions
                      link={{ ...row, id: savedAddress.id }}
                      changed={
                        savedAddress.url !== row.url ||
                        Boolean(savedAddress.binding) !== Boolean(row.binding)
                      }
                      projectId={projectId}
                      canEditProbes
                      onSaved={(probe) =>
                        setRows((current) =>
                          current.map((item) => item.id === savedAddress.id ? { ...item, probe } : item),
                        )
                      }
                    />
                  )}
                  {errors[row.key]?.id && (
                    <small className="error-text" role="alert">
                      {errors[row.key].id}
                    </small>
                  )}
                </div>
                <div className="form-card-actions">
                  <button
                    type="button"
                    className="button secondary small"
                    aria-label={`上移第 ${index + 1} 条地址`}
                    title="上移"
                    disabled={index === 0}
                    onClick={() => move(index, -1)}
                  >
                    <ArrowUp size={16} />
                  </button>
                  <button
                    type="button"
                    className="button secondary small"
                    aria-label={`下移第 ${index + 1} 条地址`}
                    title="下移"
                    disabled={index === rows.length - 1}
                    onClick={() => move(index, 1)}
                  >
                    <ArrowDown size={16} />
                  </button>
                  <DeleteIconButton
                    label={`删除第 ${index + 1} 条地址`}
                    onClick={() =>
                      setRows((current) => current.filter((item) => item.key !== row.key))
                    }
                  />
                </div>
              </div>
            );
          })}
        </fieldset>
        {conflict !== undefined && (
          <div className="service-revision-conflict">
            <strong>服务已更新到修订 {latest?.revision ?? conflict}，本次输入已保留。</strong>
            {latest ? (
              <>
                <p>
                  {latest.name} · {latest.slug} · {serviceTypeNames[latest.serviceType] ?? latest.serviceType}
                </p>
                {latest.description && <p>{latest.description}</p>}
                <ProjectAccessLinks addresses={latest.addresses} showEmpty />
                <button
                  type="button"
                  className="button secondary small"
                  onClick={() => {
                    setRevision(latest.revision);
                    setConflict(undefined);
                    setLatest(undefined);
                    setError('');
                  }}
                >
                  保留草稿并使用当前修订
                </button>
              </>
            ) : (
              <button
                type="button"
                className="button secondary small"
                disabled={busy}
                onClick={() => void readLatest()}
              >
                查看当前版本
              </button>
            )}
          </div>
        )}
      </Form>
    </Editor>
  );
}
