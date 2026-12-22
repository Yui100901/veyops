import { useState } from 'react';
import { Folder, Layers3, Pencil } from 'lucide-react';
import { message, remove } from '../../api';
import { Confirm, DeleteIconButton, Empty, Section } from '../../components';
import { GroupControl } from './NodeActions';
import { reasonLabel, type NodeGroup } from './model';
type GroupActions = { edit?: (g: NodeGroup) => void; reload: () => void };
function Composition({ group }: { group: NodeGroup }) {
  return (
    <div className="node-actions">
      {group.types.map((t) => (
        <span className="node-badge" key={t.id}>
          {t.name} × {t.count}
        </span>
      ))}
      {group.composition === 'EMPTY' && <span className="node-badge">空组</span>}
    </div>
  );
}

function Availability({ group: g }: { group: NodeGroup }) {
  return (
    <div className="node-actions">
      <GroupControl group={g} />
      {g.commonActions.map((a) => (
        <span key={a.id} className={'node-badge ' + (a.ready ? 'ACTIVE' : '')}>
          {a.name} v{a.version}
          {a.ready ? '' : ' · ' + a.blockedReasons.map(reasonLabel).join('、')}
        </span>
      ))}
      {!g.commonActions.length && (
        <span className="node-blocked">{g.blockedReasons.map(reasonLabel).join('、')}</span>
      )}
    </div>
  );
}

export function GroupBanner({
  group: g,
  shown,
  matches,
  edit,
}: {
  group: NodeGroup;
  shown: number;
  matches: number;
  edit?: GroupActions['edit'];
}) {
  return (
    <section className="node-group-banner" aria-label="完整节点组">
      <div className="node-line">
        <div className="node-actions">
          <Layers3 size={18} />
          <strong>{g.name}</strong>
          <span className={'node-badge ' + (g.composition === 'MIXED' ? 'PAUSED' : '')}>
            {g.composition === 'MIXED' ? '混合组' : g.composition === 'EMPTY' ? '空组' : '同类型组'}
          </span>
        </div>
        {edit && (
          <button className="button small secondary" onClick={() => edit(g)}>
            <Pencil size={14} />
            编辑节点组
          </button>
        )}
      </div>
      <div className="node-actions">
        <span>
          当前显示 {shown} 个 · 匹配 {matches} 个 · 全组 {g.memberCount} 个
        </span>
        <Composition group={g} />
        {matches !== g.memberCount && (
          <a className="text-link" href={'#/nodes?groupId=' + g.id}>
            查看全组
          </a>
        )}
      </div>
      <Availability group={g} />
    </section>
  );
}
export function NodeGroups({ groups, edit, reload }: { groups: NodeGroup[] } & GroupActions) {
  const [q, setQ] = useState('');
  const [deleting, setDeleting] = useState<NodeGroup>();
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  const filtered = groups.filter((g) =>
    (g.name + ' ' + g.description).toLowerCase().includes(q.trim().toLowerCase()),
  );
  async function destroy() {
    if (!deleting || busy) return;
    setBusy(true);
    try {
      await remove('/node-groups/' + deleting.id + '?expectedRevision=' + deleting.revision);
      setDeleting(undefined);
      reload();
    } catch (e) {
      setError(message(e));
    } finally {
      setBusy(false);
    }
  }
  return (
    <Section
      title={'节点组 · ' + groups.length}
      subtitle="跨类型分组可用于组织和筛选。只有全员同类型且有共同可执行动作时才可整组控制。"
      action={
        <input
          type="search"
          aria-label="搜索节点组"
          placeholder="搜索组名或说明"
          value={q}
          onChange={(e) => setQ(e.target.value)}
        />
      }
    >
      {!filtered.length && (
        <Empty
          icon={<Folder />}
          title={q ? '没有匹配的分组' : '暂无节点组'}
          description={q ? '请调整搜索条件。' : '管理员可创建空组或添加已有节点。'}
        />
      )}
      {filtered.map((g) => (
        <div className="node-group-row" key={g.id}>
          <a className="node-name" aria-label={g.name} href={'#/nodes?groupId=' + g.id}>
            <strong>{g.name}</strong>
            <small>
              {g.memberCount} 个节点{g.description ? ' · ' + g.description : ''}
            </small>
          </a>
          <Composition group={g} />
          <Availability group={g} />
          <div className="node-actions">
            {edit && (
              <>
                <button
                  className="text-button"
                  aria-label={'编辑 ' + g.name}
                  onClick={() => edit(g)}
                >
                  编辑
                </button>
                <DeleteIconButton
                  label={'删除 ' + g.name}
                  onClick={() => {
                    setError('');
                    setDeleting(g);
                  }}
                />
              </>
            )}
          </div>
        </div>
      ))}
      {deleting && (
        <Confirm
          title={'删除节点组「' + deleting.name + '」'}
          description="节点会保留。仍有有效项目、计划或基线引用时不能删除。"
          destructive
          busy={busy}
          error={error}
          onClose={() => setDeleting(undefined)}
          onConfirm={() => void destroy()}
          label="删除节点组"
        />
      )}
    </Section>
  );
}
