import { useState } from 'react';
import { Boxes, Folder, Plus, SlidersHorizontal } from 'lucide-react';
import { api, message, remove, useResource } from '../../api';
import { Confirm, Empty, ErrorBanner, Loading, Section } from '../../components';
import { InlineEditor, useInlineEditor } from '../../InlineEditor';
import {
  DefinitionEditor,
  DefinitionPreview,
  definitionPath,
  titles,
  type Editor,
  type Kind,
  type Item,
} from './DefinitionEditor';
import { stateLabels, transportLabels, type Catalog, type Named } from './model';

function DefinitionInfo({
  editor,
  catalog,
  admin,
  onClose,
  onSaved,
  edit,
}: {
  editor: Editor;
  catalog: Catalog;
  admin: boolean;
  onClose: () => void;
  onSaved: () => void;
  edit: (value: Editor) => void;
}) {
  const { kind } = editor;
  const item = editor.item!;
  const path = definitionPath(kind, item);
  const refs = useResource<(Named & { version?: number; kind: string })[]>(
    admin ? path + '/references' : null,
  );
  const [confirm, setConfirm] = useState<'DISABLED' | 'PUBLISHED' | 'DELETE'>();
  const [error, setError] = useState('');
  const [busy, setBusy] = useState(false);
  const action =
    confirm === 'DELETE'
      ? '删除'
      : confirm === 'DISABLED'
        ? '停用'
        : 'version' in item && item.state === 'DRAFT'
          ? '发布'
          : '重新启用';
  async function update() {
    setBusy(true);
    setError('');
    try {
      if (confirm === 'DELETE') await remove(path + '?expectedRevision=' + item.revision);
      else
        await api(path, {
          method: 'PATCH',
          body: JSON.stringify({ state: confirm, expectedRevision: item.revision }),
        });
      onSaved();
    } catch (e) {
      setError(message(e));
    } finally {
      setBusy(false);
    }
  }
  return (
    <InlineEditor
      title={item.name + ('version' in item ? ' · v' + item.version : '')}
      description={(item.builtin ? '内置' : '自定义') + ' · ' + item.id}
      onClose={onClose}
      wide
    >
      <div className="form-body">
        <DefinitionPreview item={item} catalog={catalog} />
        {admin && (
          <>
            <h3>引用范围</h3>
            <ErrorBanner error={refs.error} retry={refs.reload} />
            {refs.loading ? (
              <Loading />
            ) : refs.data?.length ? (
              <ul className="node-ref-list">
                {refs.data.map((r, i) => (
                  <li key={i}>
                    {r.kind === 'NODE' ? (
                      <a className="text-link" href={'#/nodes?nodeId=' + r.id}>
                        {r.name}
                      </a>
                    ) : (
                      r.name
                    )}{' '}
                    · {r.kind === 'NODE' ? '节点' : '类型'}
                    {r.version ? ' v' + r.version : ''}
                  </li>
                ))}
              </ul>
            ) : (
              !refs.error && <p className="node-dim">尚无引用</p>
            )}
          </>
        )}
        {item.builtin && <p className="node-note">系统内置定义受保护，不能编辑、停用或删除。</p>}
        {admin && !item.builtin && (
          <div className="node-actions">
            {kind !== 'capability' && (
              <button
                className="button secondary"
                onClick={() => edit({ ...editor, mode: 'metadata' })}
              >
                编辑{titles[kind]}信息
              </button>
            )}
            {'version' in item && (
              <>
                {item.state === 'DRAFT' ? (
                  <button
                    className="button secondary"
                    onClick={() => edit({ ...editor, mode: 'draft' })}
                  >
                    编辑草稿
                  </button>
                ) : (
                  <button
                    className="button secondary"
                    onClick={() => edit({ ...editor, mode: 'next' })}
                  >
                    新建版本
                  </button>
                )}
                <button
                  className="button secondary"
                  disabled={!refs.data}
                  onClick={() => setConfirm(item.state === 'PUBLISHED' ? 'DISABLED' : 'PUBLISHED')}
                >
                  {item.state === 'DRAFT'
                    ? '发布'
                    : item.state === 'PUBLISHED'
                      ? '停用'
                      : '重新启用'}
                </button>
              </>
            )}
            <button
              className="button secondary"
              disabled={refs.data?.length !== 0}
              onClick={() => setConfirm('DELETE')}
            >
              删除{titles[kind]}
            </button>
          </div>
        )}
      </div>
      {confirm && (
        <Confirm
          title={action + titles[kind] + '「' + item.name + '」'}
          description={
            confirm === 'DELETE'
              ? '删除后无法恢复。'
              : confirm === 'DISABLED'
                ? kind === 'type'
                  ? '停用后不能接入新节点，原有节点保留。'
                  : '所有绑定该版本的节点将无法使用此能力。'
                : '发布后结构固定，已有实例不会自动升级。'
          }
          label={action}
          busy={busy}
          error={error}
          destructive={confirm !== 'PUBLISHED'}
          onClose={() => {
            setConfirm(undefined);
            setError('');
          }}
          onConfirm={() => void update()}
        />
      )}
    </InlineEditor>
  );
}

export function NodeCatalog({
  catalog,
  admin,
  reload,
}: {
  catalog: Catalog;
  admin: boolean;
  reload: () => void;
}) {
  const [kind, setKind] = useState<Kind>('type');
  const [editor, edit] = useInlineEditor<Editor>();
  const [search, setSearch] = useState('');
  const [notice, setNotice] = useState('');
  const items: Item[] =
    kind === 'category'
      ? catalog.categories
      : kind === 'type'
        ? catalog.types
        : catalog.capabilities;
  const list = items.filter((v) =>
    (v.name + ' ' + v.id).toLowerCase().includes(search.trim().toLowerCase()),
  );
  function saved() {
    setNotice(titles[kind] + '已更新');
    edit(undefined);
    reload();
  }
  const actions = editor
    ? { catalog, editor, onClose: () => edit(undefined), onSaved: saved }
    : null;
  return (
    <>
      <div hidden={!!editor}>
        <Section
          title="类型与能力"
          subtitle="先定义控制动作或上报字段，再将已发布的能力加入节点类型。"
          action={
            admin && (
              <button
                className="button primary"
                onClick={() => {
                  setNotice('');
                  edit({ kind, mode: 'create' });
                }}
              >
                <Plus size={16} />
                新建{titles[kind]}
              </button>
            )
          }
        >
          <div className="node-toolbar">
            <div className="node-switch" role="group" aria-label="定义分类">
              {(
                [
                  ['type', Boxes],
                  ['capability', SlidersHorizontal],
                  ['category', Folder],
                ] as const
              ).map(([v, Icon]) => (
                <button
                  key={v}
                  aria-pressed={kind === v}
                  onClick={() => {
                    setKind(v);
                    setNotice('');
                    setSearch('');
                  }}
                >
                  <Icon size={15} />
                  {titles[v]}
                </button>
              ))}
            </div>
            <input
              type="search"
              aria-label="搜索定义"
              placeholder="搜索名称或标识"
              value={search}
              onChange={(e) => setSearch(e.target.value)}
            />
          </div>
          {notice && (
            <p role="status" className="node-notice">
              {notice}
            </p>
          )}
          {list.length === 0 ? (
            <Empty
              title={'暂无' + (search ? '匹配的' : '') + titles[kind]}
              description={
                search
                  ? '调整搜索条件。'
                  : admin
                    ? '可从右上角开始创建。'
                    : '请联系管理员发布定义。'
              }
            />
          ) : (
            <div className="node-rows">
              {list.map((v) => (
                <div className="node-catalog-row" key={definitionPath(kind, v)}>
                  <button
                    className="node-name"
                    onClick={() => {
                      setNotice('');
                      edit({ kind, mode: 'preview', item: v });
                    }}
                  >
                    <strong>
                      {v.name}
                      {'version' in v ? ' v' + v.version : ''}
                    </strong>
                    <small>{v.id}</small>
                  </button>
                  <span>
                    {'categoryId' in v
                      ? (catalog.categories.find((c) => c.id === v.categoryId)?.name ??
                        v.categoryId)
                      : 'direction' in v
                        ? transportLabels[v.adapter]
                        : '一级分类'}
                  </span>
                  <span className="node-dim">
                    {'defaults' in v
                      ? v.defaults.length + ' 项默认能力'
                      : 'direction' in v
                        ? v.direction === 'REPORT'
                          ? v.fields.length + ' 个上报字段'
                          : v.batch
                            ? '支持整组'
                            : '仅单节点'
                        : new Set(
                            catalog.types.filter((t) => t.categoryId === v.id).map((t) => t.id),
                          ).size + ' 个类型'}
                  </span>
                  <div className="node-actions">
                    <span className="node-badge">{v.builtin ? '内置' : '自定义'}</span>
                    {'state' in v && (
                      <span className={'node-badge ' + v.state}>{stateLabels[v.state]}</span>
                    )}
                  </div>
                  <button
                    className="text-button"
                    aria-label={'查看 ' + v.name + ('version' in v ? ' v' + v.version : '')}
                    onClick={() => edit({ kind, mode: 'preview', item: v })}
                  >
                    查看
                  </button>
                </div>
              ))}
            </div>
          )}
        </Section>
      </div>
      {actions &&
        (actions.editor.mode === 'preview' ? (
          <DefinitionInfo {...actions} admin={admin} edit={edit} />
        ) : (
          admin && <DefinitionEditor {...actions} />
        ))}
    </>
  );
}
