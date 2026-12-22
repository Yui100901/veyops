import { useState } from 'react';
import { api, ApiError } from '../../api';
import { Modal } from '../../components';

type GroupSnapshot = {
  id: string;
  name: string;
  memberCount: number;
  types: { name: string; count: number }[];
  commonActions: { id: string; name: string; version: number }[];
  nodeIds: string[];
  members: { id: string; name: string }[];
};
export type NodeImpact = {
  changed: boolean;
  confirmationRequired: boolean;
  impactHash: string;
  groups: {
    before: GroupSnapshot;
    after: GroupSnapshot;
    added: string[];
    removed: string[];
    reordered: boolean;
    reason: string;
  }[];
  projects: {
    projectId: string;
    projectName: string;
    label?: string;
    sourceKind: string;
    blocksRemoval: boolean;
    blockedReason?: string;
  }[];
  schedules: { id: string; name: string; reason: string; willPause: boolean }[];
  baselines: { id: string; version: number; willPause: boolean; reason: string }[];
  frozen: { sourceKind: string; count?: number }[];
};

function actions(group: GroupSnapshot) {
  return group.commonActions.map((a) => a.name + ' v' + a.version).join('、') || '无';
}
function composition(group: GroupSnapshot) {
  return group.types.map((t) => t.name + ' × ' + t.count).join('、') || '空组';
}

export function ImpactDetails({ impact: p }: { impact: NodeImpact }) {
  const paused =
    p.schedules.filter((s) => s.willPause).length + p.baselines.filter((b) => b.willPause).length;
  const groupName = (id: string) => p.groups.find((g) => g.after.id === id)?.after.name ?? id;
  return (
    <>
      {p.groups.map(({ before, after, added, removed, reordered, reason }) => (
        <section key={after.id} className="node-impact-group">
          <strong>{after.name}</strong>
          <p>
            {composition(before)} → {composition(after)}
          </p>
          <p>
            新增 {added.length} 个，移除 {removed.length} 个{reordered ? '，顺序已调整' : ''}
          </p>
          {added.length > 0 && (
            <p>
              新增成员 ·{' '}
              {after.members
                .filter((m) => added.includes(m.id))
                .map((m) => m.name)
                .join('、')}
            </p>
          )}
          {removed.length > 0 && (
            <p>
              移除成员 ·{' '}
              {before.members
                .filter((m) => removed.includes(m.id))
                .map((m) => m.name)
                .join('、')}
            </p>
          )}
          {reordered && <p>新顺序 · {after.members.map((m) => m.name).join(' → ')}</p>}
          <p>
            共同动作由「{actions(before)}」变为「{actions(after)}」
          </p>
          {reason && <small>{reason}</small>}
        </section>
      ))}
      {paused > 0 && (
        <strong role="status">将暂停 {paused} 项自动任务。恢复前需重新预览确认。</strong>
      )}
      {(p.schedules.length > 0 || p.baselines.length > 0 || p.projects.length > 0) && (
        <ul>
          {p.schedules.map((s) => (
            <li key={s.id}>
              计划「{s.name}」{s.willPause ? '将暂停' : '保持停用'} · {s.reason}
            </li>
          ))}
          {p.baselines.map((b) => (
            <li key={b.id}>
              「{groupName(b.id)}」基线 v{b.version} ·{' '}
              {b.willPause ? '定期盘点将暂停' : '保留现有基线'}
            </li>
          ))}
          {p.projects.map((r, i) => (
            <li key={i}>
              项目「{r.projectName}」· {r.label || r.sourceKind} ·{' '}
              {r.blockedReason || '下次执行按新名单校验'}
              {r.blocksRemoval ? '（阻止删除）' : ''}
            </li>
          ))}
        </ul>
      )}
      {p.frozen.length > 0 && (
        <p>
          已有 {p.frozen.reduce((total, r) => total + (r.count ?? 1), 0)}{' '}
          条冻结引用。已受理任务、维护窗口和历史报告保留原目标。
        </p>
      )}
    </>
  );
}

type Prompt = { impact: NodeImpact; resolve: (confirm: boolean) => void };
// A 409 contains the recomputed review. Keep the original form and payload
// in place and wait for an explicit decision before sending the new hash.
export function useNodeImpact() {
  const [pending, setPending] = useState<Prompt | null>(null);
  function confirm(impact: NodeImpact) {
    return new Promise<boolean>((resolve) => setPending({ impact, resolve }));
  }
  function answer(ok: boolean) {
    setPending(null);
    pending?.resolve(ok);
  }
  async function submit<T = unknown>(
    path: string,
    options: RequestInit,
    review?: NodeImpact,
  ): Promise<T | undefined> {
    let change = review;
    for (;;) {
      if (change && !(await confirm(change))) return;
      const suffix = change
        ? (path.includes('?') ? '&' : '?') + 'impactHash=' + encodeURIComponent(change.impactHash)
        : '';
      try {
        return await api<T>(path + suffix, options);
      } catch (e) {
        if (!(e instanceof ApiError) || e.status !== 409 || !e.details?.impact) throw e;
        change = e.details.impact as NodeImpact;
      }
    }
  }
  const dialog = pending && (
    <Modal title="确认变更影响" onClose={() => answer(false)}>
      <div className="form-body">
        <ImpactDetails impact={pending.impact} />
      </div>
      <div className="modal-footer">
        <button type="button" className="button secondary" onClick={() => answer(false)}>
          返回修改
        </button>
        <button type="button" className="button primary" onClick={() => answer(true)}>
          确认并保存
        </button>
      </div>
    </Modal>
  );
  return { submit, dialog, confirm };
}
