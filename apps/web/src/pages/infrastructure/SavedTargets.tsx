import { useState, type FormEvent } from 'react';
import { api, ApiError, message, post, refreshResourceLists, remove, useResource } from '../../api';
import {
  Confirm,
  DeleteIconButton,
  Empty,
  ErrorBanner,
  Field,
  Form,
  Loading,
  Modal,
} from '../../components';
import type { Server, User } from '../../models';
import type { SavedTarget } from '../operations/SavedTargetPicker';
import './saved-targets.css';

type Conditions = Pick<SavedTarget, 'tags' | 'includeServerIds' | 'excludeServerIds'>;
type Rule = 'AUTO' | 'INCLUDE' | 'EXCLUDE';

export function ServerTagFilters({
  tags,
  choices,
  onChange,
}: {
  tags: string[];
  choices: string[];
  onChange: (tags: string[]) => void;
}) {
  return (
    <details
      className="server-tag-filters"
      onBlur={(event) => {
        if (!event.currentTarget.contains(event.relatedTarget)) event.currentTarget.open = false;
      }}
      onKeyDown={(event) => {
        if (event.key === 'Escape') {
          event.currentTarget.open = false;
          event.currentTarget.querySelector('summary')?.focus();
        }
      }}
    >
      <summary aria-label="筛选服务器标签">{tags.length ? tags.join(' + ') : '全部标签'}</summary>
      <div className="server-tag-menu">
        <TagChecks choices={choices} selected={tags} onChange={onChange} />
        {Boolean(tags.length) && (
          <button className="text-button" type="button" onClick={() => onChange([])}>
            清除标签条件
          </button>
        )}
      </div>
    </details>
  );
}

function TagChecks({
  choices,
  selected,
  onChange,
}: {
  choices: string[];
  selected: string[];
  onChange: (tags: string[]) => void;
}) {
  return (
    <div className="saved-target-tags">
      {[...new Set([...choices, ...selected])].sort().map((tag) => (
        <label className="checkbox-row" key={tag}>
          <input
            type="checkbox"
            checked={selected.includes(tag)}
            onChange={(event) =>
              onChange(
                event.target.checked ? [...selected, tag] : selected.filter((item) => item !== tag),
              )
            }
          />
          {tag}
        </label>
      ))}
      {!choices.length && !selected.length && <span className="field-note">暂无服务器标签</span>}
    </div>
  );
}

type Editor = { initial?: SavedTarget; conditions: Conditions; fixedSnapshot?: boolean };

function SavedTargetEditor({
  editor,
  servers,
  onClose,
  onSaved,
}: {
  editor: Editor;
  servers: Server[];
  onClose: () => void;
  onSaved: () => void;
}) {
  const [name, setName] = useState(editor.initial?.name ?? '');
  const [conditions, setConditions] = useState(editor.conditions);
  const [query, setQuery] = useState('');
  const [error, setError] = useState('');
  const [busy, setBusy] = useState(false);
  const [stale, setStale] = useState(false);
  const { tags, includeServerIds, excludeServerIds } = conditions;
  const tooManyRules =
    tags.length > 30 || includeServerIds.length > 100 || excludeServerIds.length > 100;
  const canSave =
    !stale &&
    Boolean(name.trim()) &&
    Boolean(tags.length || includeServerIds.length) &&
    !tooManyRules;
  const active = servers.filter(
    (server) =>
      !excludeServerIds.includes(server.id) &&
      (includeServerIds.includes(server.id) ||
        (tags.length > 0 && tags.every((tag) => server.tags.includes(tag)))),
  );
  const unavailable = [...new Set([...includeServerIds, ...excludeServerIds])].filter(
    (id) => !servers.some((s) => s.id === id),
  );
  const rows = [
    ...servers,
    ...unavailable.map((id) => ({ id, name: '已不可用服务器', host: id, tags: [] })),
  ];
  const visible = rows.filter((server) =>
    [server.name, server.host, ...server.tags]
      .join(' ')
      .toLowerCase()
      .includes(query.trim().toLowerCase()),
  );
  function changeRule(id: string, rule: Rule) {
    setConditions((before) => ({
      ...before,
      includeServerIds: [
        ...before.includeServerIds.filter((item) => item !== id),
        ...(rule === 'INCLUDE' ? [id] : []),
      ],
      excludeServerIds: [
        ...before.excludeServerIds.filter((item) => item !== id),
        ...(rule === 'EXCLUDE' ? [id] : []),
      ],
    }));
  }
  async function save(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (busy || !canSave) return;
    setBusy(true);
    setError('');
    try {
      const body = { name: name.trim(), ...conditions };
      if (editor.initial)
        await api('/saved-targets/' + editor.initial.id, {
          method: 'PATCH',
          body: JSON.stringify({ ...body, expectedRevision: editor.initial.revision }),
        });
      else await post('/saved-targets', body);
      onSaved();
    } catch (cause) {
      setError(message(cause));
      if (editor.initial && cause instanceof ApiError && [404, 409].includes(cause.status)) {
        setStale(true);
        refreshResourceLists('/saved-targets');
      }
    } finally {
      setBusy(false);
    }
  }
  return (
    <Modal
      title={editor.initial ? '编辑常用目标' : '保存目标条件'}
      onClose={onClose}
      busy={busy}
      wide
    >
      <Form onSubmit={save} onCancel={onClose} busy={busy} submitDisabled={!canSave}>
        <Field label="目标名称" required>
          <input
            autoFocus
            required
            maxLength={120}
            value={name}
            onChange={(event) => setName(event.target.value)}
          />
        </Field>
        {editor.fixedSnapshot && (
          <p className="field-note">
            当前分组或搜索结果已带入「手动包含」。添加标签后也会动态匹配其他服务器。
          </p>
        )}
        <fieldset className="saved-target-fields">
          <legend>同时包含的标签</legend>
          <TagChecks
            choices={servers.flatMap((server) => server.tags)}
            selected={tags}
            onChange={(value) => setConditions({ ...conditions, tags: value })}
          />
        </fieldset>
        <fieldset className="saved-target-fields">
          <legend>手动包含或排除</legend>
          <input
            type="search"
            aria-label="查找规则中的服务器"
            value={query}
            onChange={(event) => setQuery(event.target.value)}
            placeholder="搜索服务器名称、地址或标签"
          />
          <div className="saved-target-servers">
            {visible.map(({ id, name: label, host }) => (
              <label key={id}>
                <span>
                  {label} <small>{host}</small>
                </span>
                <select
                  aria-label={label + ' 的目标规则'}
                  value={
                    includeServerIds.includes(id)
                      ? 'INCLUDE'
                      : excludeServerIds.includes(id)
                        ? 'EXCLUDE'
                        : 'AUTO'
                  }
                  onChange={(event) => changeRule(id, event.target.value as Rule)}
                >
                  <option value="AUTO">按标签条件</option>
                  <option value="INCLUDE">手动包含</option>
                  <option value="EXCLUDE">手动排除</option>
                </select>
              </label>
            ))}
            {!visible.length && <p className="field-note">没有匹配的服务器。</p>}
          </div>
        </fieldset>
        <div role="status">
          <strong>当前匹配 {active.length} 台</strong> · 手动包含 {includeServerIds.length} 台 ·
          手动排除 {excludeServerIds.length} 台
        </div>
        {tooManyRules && (
          <p className="field-note">
            每个条件最多 30 个标签、100 台手动包含和 100 台手动排除的服务器。
          </p>
        )}
        {active.length > 100 && (
          <p className="field-note">当前已超过单次执行 100 台的上限，请在执行前缩小范围。</p>
        )}
        {stale && <p className="field-note">请返回常用目标列表后重新选择。</p>}
        <ErrorBanner error={error} />
      </Form>
    </Modal>
  );
}

export function SavedTargets({
  user,
  servers,
  tags,
  visible,
  filtered,
  loading,
}: {
  user: User;
  servers: Server[];
  tags: string[];
  visible: Server[];
  filtered: boolean;
  loading: boolean;
}) {
  const [managing, setManaging] = useState(false);
  const [editor, setEditor] = useState<Editor>();
  const [deleting, setDeleting] = useState<SavedTarget>();
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  const targets = useResource<SavedTarget[]>(managing ? '/saved-targets' : null);
  function afterChange() {
    setEditor(undefined);
    setDeleting(undefined);
    setError('');
    setManaging(true);
    refreshResourceLists('/saved-targets');
  }
  async function confirmDelete() {
    if (!deleting || busy) return;
    setBusy(true);
    try {
      await remove('/saved-targets/' + deleting.id);
      afterChange();
    } catch (cause) {
      setError(message(cause));
    } finally {
      setBusy(false);
    }
  }
  return (
    <>
      <button
        type="button"
        className="button secondary small"
        disabled={loading}
        onClick={() =>
          setEditor({
            conditions: {
              tags: filtered ? [] : tags,
              includeServerIds: filtered ? visible.map((s) => s.id) : [],
              excludeServerIds: [],
            },
            fixedSnapshot: filtered,
          })
        }
      >
        保存目标条件
      </button>
      <button type="button" className="text-button" onClick={() => setManaging(true)}>
        常用目标
      </button>
      {managing && !editor && !deleting && (
        <Modal title="常用目标" onClose={() => setManaging(false)}>
          <div className="form-body">
            <ErrorBanner error={targets.error} retry={targets.reload} />
            {targets.loading ? (
              <Loading />
            ) : targets.data?.length ? (
              targets.data.map((target) => (
                <div className="saved-target-row" key={target.id}>
                  <div>
                    <strong>{target.name}</strong>
                    <p className="field-note">
                      {target.tags.join(' + ') || '手动选择'} · 包含{' '}
                      {target.includeServerIds.length} 台 · 排除 {target.excludeServerIds.length} 台
                    </p>
                  </div>
                  {(target.createdBy === user.id || user.role === 'ADMIN') && (
                    <div className="row-actions">
                      <button
                        type="button"
                        className="button secondary small"
                        aria-label={'编辑 ' + target.name}
                        onClick={() =>
                          setEditor({
                            initial: target,
                            conditions: {
                              tags: target.tags,
                              includeServerIds: target.includeServerIds,
                              excludeServerIds: target.excludeServerIds,
                            },
                          })
                        }
                      >
                        编辑
                      </button>
                      <DeleteIconButton
                        label={'删除 ' + target.name}
                        onClick={() => {
                          setError('');
                          setDeleting(target);
                        }}
                      />
                    </div>
                  )}
                </div>
              ))
            ) : (
              !targets.error && (
                <Empty
                  title="暂无常用目标"
                  description="在服务器列表选择标签后点击「保存目标条件」。"
                />
              )
            )}
          </div>
        </Modal>
      )}
      {editor && (
        <SavedTargetEditor
          editor={editor}
          servers={servers}
          onClose={() => setEditor(undefined)}
          onSaved={afterChange}
        />
      )}
      {deleting && (
        <Confirm
          title="删除常用目标"
          description={'删除「' + deleting.name + '」后将无法再用这组条件执行。'}
          label="删除"
          destructive
          busy={busy}
          error={error}
          onClose={() => setDeleting(undefined)}
          onConfirm={() => void confirmDelete()}
        />
      )}
    </>
  );
}
