import { useState, type FormEvent } from 'react';
import { ArrowDown, ArrowUp, Minus, Plus } from 'lucide-react';
import { InlineEditor } from '../../InlineEditor';
import { ApiError, message, post, useResource } from '../../api';
import { ErrorBanner, Field, Form, Loading } from '../../components';
import { useNodeImpact, type NodeImpact } from './NodeImpact';
import type { GroupMember, NodeGroup, Page } from './model';

function MemberPicker({
  selected,
  setSelected,
}: {
  selected: GroupMember[];
  setSelected: (members: GroupMember[]) => void;
}) {
  const [query, setQuery] = useState('');
  const [page, setPage] = useState(1);
  const search = new URLSearchParams({ page: String(page), pageSize: '12', q: query.trim() });
  const { data, loading, error, reload } = useResource<Page>('/nodes?' + search);
  function move(i: number, offset: number) {
    const next = selected.slice();
    const j = i + offset;
    [next[i], next[j]] = [next[j], next[i]];
    setSelected(next);
  }
  return (
    <div className="node-pickers">
      <section className="node-picker">
        <h3>可选节点</h3>
        <input
          type="search"
          aria-label="搜索可选节点"
          placeholder="按名称、类型或主机搜索"
          maxLength={160}
          value={query}
          onChange={(e) => {
            setQuery(e.target.value);
            setPage(1);
          }}
          onKeyDown={(e) => {
            if (e.key === 'Enter') e.preventDefault();
          }}
        />
        <ErrorBanner error={error} retry={reload} />
        {loading ? (
          <Loading />
        ) : (
          !error && (
            <>
              <div className="node-roster">
                {data?.items.map((m) => {
                  const added = selected.some((s) => s.id === m.id);
                  return (
                    <div className="node-member" key={m.id}>
                      <span>
                        {m.name}
                        <small>
                          {m.typeName} · {m.state === 'ACTIVE' ? '启用中' : '已暂停'}
                        </small>
                      </span>
                      <button
                        type="button"
                        className="button secondary small"
                        aria-label={'添加 ' + m.name}
                        disabled={added || selected.length >= 100}
                        onClick={() => setSelected([...selected, m])}
                      >
                        {added ? (
                          '已添加'
                        ) : (
                          <>
                            <Plus size={13} />
                            添加
                          </>
                        )}
                      </button>
                    </div>
                  );
                })}
                {!data?.items.length && <p className="node-dim">没有匹配节点</p>}
              </div>
              {data && data.total > data.pageSize && (
                <div className="node-line">
                  <button
                    type="button"
                    className="text-button"
                    disabled={page === 1}
                    onClick={() => setPage(page - 1)}
                  >
                    上一页
                  </button>
                  <small>
                    {page} / {Math.ceil(data.total / data.pageSize)}
                  </small>
                  <button
                    type="button"
                    className="text-button"
                    disabled={page * data.pageSize >= data.total}
                    onClick={() => setPage(page + 1)}
                  >
                    下一页
                  </button>
                </div>
              )}
            </>
          )
        )}
      </section>
      <section className="node-picker">
        <h3>组内成员 · {selected.length} / 100</h3>
        <p className="node-dim">搜索不改变名单。整组操作按此顺序预览。</p>
        <div className="node-roster">
          {selected.map((m, i) => (
            <div key={m.id} className="node-member">
              <span>
                {i + 1}. {m.name}
                <small>
                  {m.typeName}
                  {m.state === 'PAUSED' ? ' · 已暂停' : ''}
                </small>
              </span>
              <div className="node-member-tools">
                <button
                  className="text-button"
                  type="button"
                  title="上移"
                  aria-label={'上移 ' + m.name}
                  disabled={i === 0}
                  onClick={() => move(i, -1)}
                >
                  <ArrowUp size={16} />
                </button>
                <button
                  className="text-button"
                  type="button"
                  title="下移"
                  aria-label={'下移 ' + m.name}
                  disabled={i === selected.length - 1}
                  onClick={() => move(i, 1)}
                >
                  <ArrowDown size={16} />
                </button>
                <button
                  className="text-button"
                  type="button"
                  title="移出分组"
                  aria-label={'移出 ' + m.name}
                  onClick={() => setSelected(selected.filter((s) => s.id !== m.id))}
                >
                  <Minus size={16} />
                </button>
              </div>
            </div>
          ))}
          {!selected.length && <p className="node-dim">可以保存空组，添加成员前不能整组执行。</p>}
        </div>
      </section>
    </div>
  );
}

export function NodeGroupEditor({
  group,
  onClose,
  onSaved,
}: {
  group?: NodeGroup;
  onClose: () => void;
  onSaved: (g: NodeGroup) => void;
}) {
  const [selected, setSelected] = useState(group?.members ?? []);
  const [name, setName] = useState(group?.name ?? '');
  const [description, setDescription] = useState(group?.description ?? '');
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  const [conflict, setConflict] = useState(false);
  const impact = useNodeImpact();
  const mixed = new Set(selected.map((n) => n.typeId)).size > 1;
  async function save(e: FormEvent) {
    e.preventDefault();
    if (busy || conflict) return;
    setBusy(true);
    setError('');
    const body = {
      name: name.trim(),
      description,
      nodeIds: selected.map((n) => n.id),
      expectedRevision: group?.revision,
    };
    try {
      if (!group) {
        onSaved(await post<NodeGroup>('/node-groups', body));
        return;
      }
      const path = '/node-groups/' + group.id;
      const review = await post<NodeImpact>(path + '/impact', body);
      const updated = await impact.submit<NodeGroup>(
        path,
        { method: 'PATCH', body: JSON.stringify(body) },
        review.changed ? review : undefined,
      );
      if (updated) onSaved(updated);
    } catch (e) {
      setError(message(e));
      if (e instanceof ApiError && e.status === 409) setConflict(true);
    } finally {
      setBusy(false);
    }
  }
  return (
    <InlineEditor title={group ? '编辑节点组' : '新建节点组'} onClose={onClose} busy={busy} wide>
      {impact.dialog}
      <Form
        onSubmit={save}
        onCancel={onClose}
        busy={busy}
        error={error}
        submitDisabled={conflict}
        submit={group ? '预览并保存' : '创建节点组'}
      >
        <div className="node-field-grid">
          <Field label="节点组名称" required>
            <input
              required
              maxLength={100}
              autoFocus
              value={name}
              onChange={(e) => setName(e.target.value)}
            />
          </Field>
          <Field label="分组说明">
            <input
              value={description}
              maxLength={2000}
              onChange={(e) => setDescription(e.target.value)}
            />
          </Field>
        </div>
        {mixed && (
          <p role="status" className="node-note">
            当前包含不同类型的节点，可用于筛选，不能整组控制。
          </p>
        )}
        <MemberPicker selected={selected} setSelected={setSelected} />
        {conflict && <p role="alert">清单已保留，请返回并刷新分组后核对最新成员。</p>}
      </Form>
    </InlineEditor>
  );
}
