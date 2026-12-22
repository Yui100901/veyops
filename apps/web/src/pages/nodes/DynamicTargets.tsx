import { useState } from 'react';
import { Field, Section } from '../../components';
import { ActionButton } from './NodeActions';
import { parseTags, type Catalog, type NodeGroup } from './model';

export function DynamicTargets({
  catalog,
  groups,
  admin,
  params,
}: {
  catalog: Catalog;
  groups: NodeGroup[];
  admin: boolean;
  params: URLSearchParams;
}) {
  const [typeId, setType] = useState(params.get('typeId') ?? '');
  const [groupId, setGroup] = useState(params.get('groupId') ?? '');
  const [tags, setTags] = useState(params.getAll('tag').join('，'));
  const kinds = Array.from(
    new Map(catalog.types.filter((v) => v.state === 'PUBLISHED').map((v) => [v.id, v.name])),
  );
  const actions = catalog.capabilities.filter(
    (v) =>
      v.direction === 'ACTION' &&
      v.batch &&
      v.state === 'PUBLISHED' &&
      (admin || v.permission === 'OPERATOR') &&
      v.builtin === (typeId === 'server'),
  );
  const scope = groups.find((g) => g.id === groupId);
  const blocked =
    groupId &&
    (!scope || scope.composition !== 'SINGLE_TYPE' || scope.members[0]?.typeId !== typeId);
  const dynamic = { typeId, groupId: groupId || undefined, tags: parseTags(tags) };
  const label = kinds.find(([id]) => id === typeId)?.[1];
  return (
    <Section
      title="动态群控"
      subtitle="按类型和全部标签匹配，最多 100 个目标。确认前会重新核对完整名单。"
    >
      <div className="section-body form-stack">
        <div className="node-field-grid">
          <Field label="目标类型" required>
            <select
              aria-label="目标类型"
              value={typeId}
              onChange={(e) => {
                setType(e.target.value);
                setGroup('');
              }}
            >
              <option value="">选择节点类型</option>
              {kinds.map(([id, name]) => (
                <option key={id} value={id}>
                  {name}
                </option>
              ))}
            </select>
          </Field>
          <Field label="分组范围">
            <select
              aria-label="分组范围"
              value={groupId}
              onChange={(e) => setGroup(e.target.value)}
            >
              <option value="">全部同类型节点</option>
              {groups.map((g) => (
                <option
                  key={g.id}
                  value={g.id}
                  disabled={g.composition !== 'SINGLE_TYPE' || g.members[0]?.typeId !== typeId}
                >
                  {g.name}
                  {g.composition === 'MIXED'
                    ? ' · 混合组'
                    : g.composition === 'EMPTY'
                      ? ' · 空组'
                      : ''}
                </option>
              ))}
            </select>
          </Field>
          <Field label="必须包含的标签" hint="用逗号分隔，留空时不限制标签。">
            <input
              aria-label="必须包含的标签"
              value={tags}
              maxLength={1300}
              onChange={(e) => setTags(e.target.value)}
              placeholder="例如 机房，东区"
            />
          </Field>
        </div>
        <div className="node-line">
          <span className="node-dim">
            {!label
              ? '先选择要控制的类型。'
              : blocked
                ? '范围无效，请选择同类型节点组。'
                : !actions.length
                  ? '没有可选的已发布批量动作。'
                  : '预览会检查每个节点的权限、动作版本和参数范围。暂停成员也参与校验。'}
          </span>
          <ActionButton
            key={JSON.stringify(dynamic)}
            target={{ dynamic }}
            name={[label, scope?.name, ...dynamic.tags].filter(Boolean).join(' · ')}
            actions={label && !blocked ? actions : []}
          />
        </div>
      </div>
    </Section>
  );
}
