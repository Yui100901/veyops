import { useRef, useState } from 'react';
import { Play, RotateCcw } from 'lucide-react';
import { ApiError, message, navigate, post } from '../../api';
import { ErrorBanner, Modal } from '../../components';
import { graphKey } from '../execution-graph/execution-graph-definition';
import { ActionInputs, type ActionDraft } from './ActionInputs';
import { ActionReview, type Preview } from './ActionReview';
import { reasonLabel, type Capability, type NodeDetail, type NodeGroup } from './model';

type Confirmation = { previewId: string; confirmationId: string };
type Request =
  | { dynamic: NonNullable<import('../../models').NodeTaskSource['dynamic']> }
  | { nodeId: string }
  | { groupId: string }
  | { sourceTaskId: string; nodeIds: string[] };
type Review = { preview: Preview; confirmation: Confirmation; action?: Capability };
function remember(key: string, confirmation?: Confirmation) {
  try {
    if (confirmation) sessionStorage.setItem(key, JSON.stringify(confirmation));
    else sessionStorage.removeItem(key);
  } catch {
    /* Private browsing may only allow recovery within this page. */
  }
}
function recall(key: string): Confirmation | undefined {
  try {
    const v = JSON.parse(sessionStorage.getItem(key) ?? 'null');
    if (typeof v?.previewId === 'string' && typeof v?.confirmationId === 'string')
      return { previewId: v.previewId, confirmationId: v.confirmationId };
  } catch {
    /* Nothing recoverable. */
  }
}

export function SingleControl({ node }: { node: NodeDetail }) {
  const bound = node.bindings.filter((b) => b.direction === 'ACTION');
  const actions = bound.filter((b) => b.canControl && b.enabled && b.ready);
  return (
    <>
      <ActionButton key={node.id} target={{ nodeId: node.id }} name={node.name} actions={actions} />
      {!actions.length && (
        <span className="node-blocked">
          {bound.length
            ? reasonLabel(bound.find((b) => b.reason)?.reason ?? 'FORBIDDEN')
            : node.bindings.length
              ? '仅提供数据上报'
              : '未绑定控制动作'}
        </span>
      )}
    </>
  );
}
export function GroupControl({ group }: { group: NodeGroup }) {
  return (
    <ActionButton
      key={group.id}
      name={group.name}
      target={{ groupId: group.id }}
      actions={group.canControl ? group.commonActions.filter((a) => a.ready) : []}
    />
  );
}

export function ActionButton({
  target,
  name,
  actions = [],
  base = '/node-actions',
}: {
  target: Request;
  name: string;
  actions?: Capability[];
  base?: string;
}) {
  const group = 'groupId' in target;
  const dynamic = 'dynamic' in target;
  const retry = 'sourceTaskId' in target;
  const storageKey =
    'veyops:node-confirm:' +
    (base === '/node-actions' ? '' : base + ':') +
    (retry
      ? 'retry:' + target.sourceTaskId
      : group
        ? 'group:' + target.groupId
        : dynamic
          ? 'dynamic'
          : 'node:' + target.nodeId);
  const [pending, setPending] = useState(() => recall(storageKey));
  const [open, setOpen] = useState(false);
  const [review, setReview] = useState<Review>();
  const [draft, setDraft] = useState<ActionDraft>();
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  const [invalid, setInvalid] = useState<string>();
  const [stale, setStale] = useState(false);
  const lock = useRef(false);
  const label = pending
    ? '查询原结果'
    : retry
      ? '预览重试（' + target.nodeIds.length + '）'
      : group
        ? '整组控制'
        : dynamic
          ? '配置动态动作'
          : '控制节点';
  const Icon = retry ? RotateCcw : Play;
  function reset() {
    setReview(undefined);
    setError('');
    setInvalid(undefined);
    setStale(false);
  }
  function close() {
    setOpen(false);
    reset();
    setDraft(undefined);
  }
  function block() {
    if (lock.current) return false;
    lock.current = true;
    setBusy(true);
    setError('');
    setInvalid(undefined);
    return true;
  }
  function release() {
    lock.current = false;
    setBusy(false);
  }
  async function preview(action?: Capability, params?: ActionDraft) {
    if (!block()) return;
    setDraft(params);
    try {
      const result = await post<Preview>(
        base + (retry ? '/retry-preview' : '/preview'),
        retry ? target : { target, ...params },
        AbortSignal.timeout(30000),
      );
      setReview({
        preview: result,
        action,
        confirmation: { previewId: result.previewId, confirmationId: graphKey('node') },
      });
      setStale(false);
    } catch (e) {
      const details = e instanceof ApiError ? e.details : undefined;
      const blocked = details?.blockedTarget as { name?: string } | undefined;
      const scope = typeof details?.count === 'number' ? '匹配 ' + details.count + ' 个目标。' : '';
      const targetName = blocked?.name
        ? '请核对第 ' + details?.position + ' 个节点「' + blocked.name + '」。'
        : '';
      setError(scope + targetName + message(e));
      if (e instanceof ApiError && typeof e.details?.field === 'string')
        setInvalid(e.details.field);
    } finally {
      release();
    }
  }
  function keep(value?: Confirmation) {
    remember(storageKey, value);
    setPending(value);
  }
  async function confirm(pair: Confirmation, lookup: boolean) {
    if (!block()) return;
    // A reload may lose the response. Retain only opaque IDs in this tab.
    remember(storageKey, pair);
    try {
      const result = await post<{ taskId: string | null }>(
        base + (lookup ? '/confirmation' : '/execute'),
        pair,
        AbortSignal.timeout(20000),
      );
      keep();
      if (!result.taskId) {
        setError('尚未查到已创建的任务。请核对后再确认。');
        if (!review) setStale(true);
        return;
      }
      const from = window.location.hash.slice(1);
      const query = /^\/nodes(?:\?|$)/.test(from) ? '?nodesFrom=' + encodeURIComponent(from) : '';
      navigate('/tasks/' + encodeURIComponent(result.taskId) + query);
    } catch (e) {
      if (e instanceof ApiError && e.status >= 400 && e.status < 500) {
        keep();
        setStale(true);
        const changes = e.details?.changes;
        setError(
          [
            message(e),
            ...(Array.isArray(changes) ? changes.filter((c) => typeof c === 'string') : []),
          ].join('。'),
        );
      } else {
        keep(pair);
        setError('未收到确认结果，指令可能已生效。请查询原结果，避免重复执行。');
      }
    } finally {
      release();
    }
  }
  function start() {
    reset();
    setOpen(true);
    if (pending) void confirm(pending, true);
    else if (retry) void preview();
  }
  function revisit() {
    if (review) void preview(review.action, draft);
    else if (retry) void preview();
    else reset();
  }
  const unavailable = retry ? !target.nodeIds.length : !actions.length;
  if (!pending && unavailable && !open) return null;
  return (
    <>
      <button type="button" className="button primary small" onClick={start} disabled={busy}>
        <Icon size={14} aria-hidden />
        {label}
      </button>
      {open && (
        <Modal
          title={pending ? '查询原结果' : review ? '核对执行范围' : retry ? '重试失败目标' : label}
          description={name}
          onClose={close}
          wide
          busy={busy}
        >
          {!pending && !review && !retry && !stale && !unavailable ? (
            <ActionInputs
              actions={actions}
              group={group || dynamic}
              dynamic={dynamic}
              busy={busy}
              initial={draft}
              invalid={invalid}
              error={error}
              onPreview={(action, body) => void preview(action, body)}
              onCancel={close}
            />
          ) : (
            <>
              <div className="form-body">
                {review && <ActionReview preview={review.preview} fields={review.action?.fields} />}
                {pending && <p>使用原来的确认编号查询任务，不会再次发出指令。</p>}
                {!pending && !review && busy && <p role="status">正在核对目标…</p>}
                {!pending && unavailable && (
                  <p>当前没有可执行的目标。请关闭并刷新页面后重新核对。</p>
                )}
                <ErrorBanner error={error} />
              </div>
              <div className="modal-footer">
                <button type="button" disabled={busy} className="button secondary" onClick={close}>
                  关闭
                </button>
                {review && !pending && !retry && !unavailable && (
                  <button
                    type="button"
                    disabled={busy}
                    className="button secondary"
                    onClick={reset}
                  >
                    修改参数
                  </button>
                )}
                {pending ? (
                  <button
                    className="button primary"
                    disabled={busy}
                    onClick={() => void confirm(pending, true)}
                  >
                    查询原结果
                  </button>
                ) : unavailable ? null : stale || !review ? (
                  <button className="button primary" disabled={busy} onClick={revisit}>
                    重新核对
                  </button>
                ) : (
                  <button
                    className="button primary"
                    disabled={busy}
                    onClick={() => void confirm(review.confirmation, false)}
                  >
                    确认执行 {review.preview.count} 个节点
                  </button>
                )}
              </div>
            </>
          )}
        </Modal>
      )}
    </>
  );
}
