import { ArrowDown, ArrowUp, Plus } from 'lucide-react';
import { DeleteIconButton, ErrorBanner, Field } from '../../../components';
import { useResourceRole } from '../../../ResourceCreateLink';
import type { ProjectDetail } from '../../../models';
import {
  CreateCredentialButton,
  useCredentialChoices,
} from '../../infrastructure/CredentialCreateForm';
import { GraphCreateResourceLink } from '../GraphCreateResourceLink';
import { type SimplifiedEnvironmentEntry, type SimplifiedSource } from '../simplified-flow';
import { ResourceSelect, useProjectEnvironmentSets } from './ExecutionGraphFields';

const credentialTypes = ['API_KEY', 'API_SECRET', 'CUSTOM_SECRET', 'USERNAME_PASSWORD'] as const;
const fieldId = 'start.environmentEntries';
const entryKinds = [
  { title: '项目变量集合', entry: { kind: 'SET', environmentSetId: '' } },
  { title: '加载文件', entry: { kind: 'FILE', sourceId: '', path: '' } },
  { title: '单个变量', entry: { kind: 'VARIABLE', key: '', value: '' } },
] satisfies { title: string; entry: SimplifiedEnvironmentEntry }[];

export function SimplifiedEnvironmentSettings({
  entries,
  sources,
  project,
  canEdit,
  change,
}: {
  entries: SimplifiedEnvironmentEntry[];
  sources: SimplifiedSource[];
  project: ProjectDetail;
  canEdit: boolean;
  change: (entries: SimplifiedEnvironmentEntry[]) => void;
}) {
  const role = useResourceRole();
  const sets = useProjectEnvironmentSets(
    project.id,
    !!project.id && entries.some((entry) => entry.kind === 'SET'),
  );
  const usesCredentials = entries.some(
    (entry) => entry.kind === 'VARIABLE' && entry.value === undefined,
  );
  const credentials = useCredentialChoices(usesCredentials);
  const credentialOptions = (credentials.data ?? []).filter(
    ({ status, type }) => status === 'ACTIVE' && credentialTypes.some((kind) => kind === type),
  );

  function replace(index: number, next: SimplifiedEnvironmentEntry) {
    change(entries.map((entry, position) => (position === index ? next : entry)));
  }

  function move(index: number, offset: -1 | 1) {
    const next = [...entries];
    const other = index + offset;
    [next[index], next[other]] = [next[other]!, next[index]!];
    change(next);
  }

  return (
    <fieldset className="graph-fields graph-environment-settings" data-graph-node-field={fieldId}>
      <legend>环境变量</legend>
      {entries.length > 0 ? (
        <p className="field-note">按列表顺序加载，后面的同名变量覆盖前面的值。</p>
      ) : (
        <p className="field-note">暂无环境变量条目。</p>
      )}
      <ol className="graph-environment-entries">
        {entries.map((entry, index) => {
          const path = `${fieldId}.${index}`;
          const title = entryKinds.find(({ entry: sample }) => sample.kind === entry.kind)!.title;
          return (
            <li key={`${index}:${entry.kind}`}>
              <div
                className="graph-field-card graph-entry-card form-card-with-actions"
                data-graph-node-field={path}
              >
                <div className="graph-entry-body">
                  <div className="graph-environment-entry-heading">
                    <strong>{title}</strong>
                    {canEdit && (
                      <div className="heading-actions graph-environment-entry-actions">
                        <button
                          type="button"
                          className="button secondary small icon-button"
                          aria-label={`上移第 ${index + 1} 项`}
                          title="上移"
                          disabled={index === 0}
                          onClick={() => move(index, -1)}
                        >
                          <ArrowUp size={14} aria-hidden="true" />
                        </button>
                        <button
                          type="button"
                          className="button secondary small icon-button"
                          aria-label={`下移第 ${index + 1} 项`}
                          title="下移"
                          disabled={index === entries.length - 1}
                          onClick={() => move(index, 1)}
                        >
                          <ArrowDown size={14} aria-hidden="true" />
                        </button>
                      </div>
                    )}
                  </div>
                  {entry.kind === 'SET' && (
                    <div data-graph-node-field={path + '.environmentSetId'}>
                      <ResourceSelect
                        label="变量集合"
                        empty="选择变量集合"
                        options={sets.data ?? []}
                        value={entry.environmentSetId}
                        change={(value) =>
                          replace(index, { ...entry, environmentSetId: value ?? '' })
                        }
                        disabled={!canEdit || sets.loading}
                      />
                    </div>
                  )}
                  {entry.kind === 'FILE' && (
                    <div className="form-grid">
                      <Field label="文件所在源码">
                        <select
                          data-graph-node-field={path + '.sourceId'}
                          value={entry.sourceId}
                          disabled={!canEdit}
                          onChange={(event) =>
                            replace(index, { ...entry, sourceId: event.target.value })
                          }
                        >
                          <option value="">选择源码</option>
                          {entry.sourceId && !sources.some(({ id }) => id === entry.sourceId) && (
                            <option value={entry.sourceId} disabled>
                              源码不可用
                            </option>
                          )}
                          {sources.map(({ id, repositoryId }, sourceIndex) => (
                            <option key={id} value={id}>
                              {project.repositories.find(
                                (repository) => repository.id === repositoryId,
                              )?.name ?? '源码 ' + (sourceIndex + 1)}
                            </option>
                          ))}
                        </select>
                      </Field>
                      <Field label="仓库内相对路径">
                        <input
                          data-graph-node-field={path + '.path'}
                          maxLength={1024}
                          placeholder=".env.test"
                          value={entry.path}
                          readOnly={!canEdit}
                          onChange={(event) =>
                            replace(index, { ...entry, path: event.target.value })
                          }
                        />
                      </Field>
                    </div>
                  )}
                  {entry.kind === 'VARIABLE' && (
                    <>
                      <div className="form-grid">
                        <Field label="变量名">
                          <input
                            data-graph-node-field={path + '.key'}
                            maxLength={128}
                            placeholder="BUILD_PROFILE"
                            value={entry.key}
                            readOnly={!canEdit}
                            onChange={(event) =>
                              replace(index, { ...entry, key: event.target.value })
                            }
                          />
                        </Field>
                        {entry.value === undefined ? (
                          <div data-graph-node-field={path + '.credentialId'}>
                            <ResourceSelect
                              label="敏感变量凭据"
                              empty="选择凭据引用"
                              options={credentialOptions}
                              value={entry.credentialId}
                              change={(credentialId) => replace(index, { ...entry, credentialId })}
                              disabled={!canEdit}
                            />
                          </div>
                        ) : (
                          <Field label="变量值">
                            <input
                              data-graph-node-field={path + '.value'}
                              maxLength={65536}
                              value={entry.value}
                              readOnly={!canEdit}
                              onChange={(event) =>
                                replace(index, { ...entry, value: event.target.value })
                              }
                            />
                          </Field>
                        )}
                      </div>
                      <label className="checkbox-row">
                        <input
                          type="checkbox"
                          checked={entry.value === undefined}
                          disabled={!canEdit}
                          onChange={(event) =>
                            replace(index, {
                              ...entry,
                              value: event.target.checked ? undefined : '',
                              credentialId: undefined,
                            })
                          }
                        />
                        使用敏感凭据
                      </label>
                    </>
                  )}
                </div>
                {canEdit && (
                  <div className="form-card-actions">
                    <DeleteIconButton
                      label={`移除第 ${index + 1} 项 ${title}`}
                      onClick={() => change(entries.filter((_, position) => position !== index))}
                    />
                  </div>
                )}
              </div>
            </li>
          );
        })}
      </ol>
      <ErrorBanner error={sets.error} retry={sets.reload} />
      <ErrorBanner error={credentials.error} retry={credentials.reload} />
      {canEdit && (
        <div className="graph-environment-actions">
          <div className="heading-actions">
            {entryKinds
              .filter(({ entry }) => entry.kind !== 'SET' || project.id)
              .map(({ title, entry }) => (
                <button
                  type="button"
                  className="button secondary small add-action"
                  key={entry.kind}
                  disabled={entries.length >= 40 || (entry.kind === 'FILE' && !sources.length)}
                  title={entry.kind === 'FILE' && !sources.length ? '请先添加源码' : undefined}
                  onClick={() =>
                    change([
                      ...entries,
                      entry.kind === 'FILE' && sources.length === 1
                        ? { ...entry, sourceId: sources[0]!.id }
                        : entry,
                    ])
                  }
                >
                  <Plus size={14} aria-hidden="true" />
                  {entry.kind === 'FILE' ? title : '添加' + title}
                </button>
              ))}
            <GraphCreateResourceLink
              project={project}
              resource="environment-sets"
              onReturn={sets.reload}
            />
            {usesCredentials && role === 'ADMIN' && (
              <CreateCredentialButton
                types={credentialTypes}
                onCreated={(item) => {
                  credentials.includeCreated(item);
                  const empty = entries.filter(
                    (entry) =>
                      entry.kind === 'VARIABLE' && entry.value === undefined && !entry.credentialId,
                  );
                  if (empty.length === 1 && empty[0].kind === 'VARIABLE') {
                    replace(entries.indexOf(empty[0]), { ...empty[0], credentialId: item.id });
                  }
                }}
              />
            )}
          </div>
          {entries.length > 0 && (
            <DeleteIconButton label="清空环境变量" onClick={() => change([])} />
          )}
        </div>
      )}
    </fieldset>
  );
}
