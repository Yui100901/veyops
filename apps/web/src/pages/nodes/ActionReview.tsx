import { useLayoutEffect, useRef } from 'react';
import { BatchList } from './BatchList';
import { formatTime } from '../../api';
import type { NodeActionPolicy, NodeTaskSource } from '../../models';
import type { GroupMember, Values, Descriptor } from './model';

export type Preview = {
  previewId: string;
  expiresAt: number;
  count: number;
  taskType: 'NODE_ACTION' | 'COMMAND';
  source: NodeTaskSource;
  sourceTaskId?: string;
  members: GroupMember[];
  capability: { key: string; name: string; version: number };
  parameters: Values;
  policy: NodeActionPolicy;
  batches?: import('../../models').NodeBatch[];
};
export function policyText(p: NodeActionPolicy) {
  return [
    p.strategy === 'BATCHED'
      ? (p.canary ? '先验证首台，' : '') +
        '每批 ' +
        p.batchSize +
        ' 台，最多并发 ' +
        p.maxParallel +
        ' 台，成功率至少 ' +
        p.successPercent +
        '%'
      : p.strategy === 'SEQUENTIAL'
        ? '按名单顺序串行'
        : '并行 · 最多 ' + p.maxParallel + ' 个',
    p.failurePolicy === 'STOP'
      ? '失败后停止'
      : p.strategy === 'BATCHED'
        ? '完成本批后判断'
        : '失败后继续',
    p.receiptTimeoutSeconds ? '回执时限 ' + p.receiptTimeoutSeconds + ' 秒' : '',
  ]
    .filter(Boolean)
    .join('，');
}

export function SourceLink({ source, search }: { source: NodeTaskSource; search?: string }) {
  const from = new URLSearchParams(search).get('nodesFrom');
  const group = source.kind === 'GROUP';
  const dynamic = source.dynamic;
  const query = new URLSearchParams({ tab: 'dynamic' });
  if (dynamic) {
    query.set('typeId', dynamic.typeId);
    if (dynamic.groupId) query.set('groupId', dynamic.groupId);
    for (const tag of dynamic.tags ?? []) query.append('tag', tag);
  }
  const href = dynamic
    ? '#/nodes?' + query.toString()
    : from && /^\/nodes(?:\?|$)/.test(from)
      ? '#' + from
      : '#/nodes?' + (group ? 'groupId' : 'nodeId') + '=' + encodeURIComponent(source.id);
  return (
    <a className="text-link" href={href}>
      返回{dynamic ? '动态群控' : group ? '节点组' : '节点'} · {source.name}
    </a>
  );
}

export function ActionReview({ preview: p, fields }: { preview: Preview; fields?: Descriptor[] }) {
  const heading = useRef<HTMLHeadingElement>(null);
  useLayoutEffect(() => {
    heading.current?.focus();
  }, [p.previewId]);
  const dynamic = p.source.dynamic;
  const group = p.source.kind === 'GROUP';
  return (
    <>
      <div className="node-confirm-scope">
        <h3 tabIndex={-1} ref={heading}>
          {p.source.name} ·{' '}
          {p.sourceTaskId
            ? '重试所选 ' + p.count + ' 个失败目标'
            : group
              ? '全组 ' + p.count + ' 个节点'
              : dynamic
                ? '匹配 ' + p.count + ' 个节点'
                : '单个节点'}
        </h3>
        <p>
          {p.sourceTaskId
            ? '沿用来源任务的参数和策略。只对下列失败目标创建新任务。'
            : group
              ? '将操作完整节点组，包含被筛选或分页隐藏的成员。'
              : dynamic
                ? '类型 ' +
                  dynamic.typeId +
                  ' · ' +
                  (dynamic.groupId ? '组内筛选' : '全部同类型节点') +
                  ' · ' +
                  (dynamic.tags?.length ? '全部标签 ' + dynamic.tags.join('、') : '不限标签') +
                  '。只对本次名单执行。'
                : '只操作以下节点。'}
        </p>
        <ol aria-label="本次全部目标" className="node-action-members">
          {p.members.map((m) => (
            <li key={m.id}>
              <strong>{m.name}</strong> · {m.typeName}
              <small>{m.id}</small>
            </li>
          ))}
        </ol>
      </div>
      <BatchList rows={p.batches} />
      <dl className="node-properties">
        <div>
          <dt>执行动作</dt>
          <dd>
            {p.capability.name} · v{p.capability.version}
          </dd>
        </div>
        <div>
          <dt>执行策略</dt>
          <dd>{policyText(p.policy)}</dd>
        </div>
        {Object.entries(p.parameters).map(([key, value]) => {
          const f = fields?.find((f) => f.key === key);
          return (
            <div key={key}>
              <dt>{f?.label ?? key}</dt>
              <dd className="node-confirm-value">
                {typeof value === 'boolean' ? (value ? '开启' : '关闭') : String(value)}
                {f?.unit ? ' ' + f.unit : ''}
              </dd>
            </div>
          );
        })}
      </dl>
      <div className="node-action-warning">
        {p.taskType === 'COMMAND'
          ? '命令会以已配置的 SSH 账号执行，可能修改系统或影响服务。'
          : '操作可能立即改变设备状态。已发出的指令无法通过取消任务撤回。'}
        请核对名单和参数。预览有效至 {formatTime(p.expiresAt)}。
      </div>
    </>
  );
}
