import { ModuleContext, useModule } from '../../modules';
import { useContext, useEffect, useRef, useState } from 'react';
import { graphKey } from '../execution-graph/execution-graph-definition';
import { History, MessageSquarePlus, Pencil, Send, ShieldCheck } from 'lucide-react';
import { api, formatTime, message, post, remove, useResource } from '../../api';
import { Confirm, DeleteIconButton, ErrorBanner } from '../../components';
import type { Server, User } from '../../models';
import { actionLabels, modes, ProposalPreview, riskLabels, type AIMode, type Proposal } from './AI';
import { AgentResources, type AgentResource } from './AgentResources';
import { AgentToolResult } from './AgentToolResult';
import type { TemplateRequest } from './agent-template';

type Session = {
  id: string;
  title: string;
  updatedAt: number;
  mode: AIMode;
  effectiveMode: AIMode;
  resources: AgentResource[];
};
type ChatMessage = {
  id: string;
  role: string;
  content: string;
  createdAt: number;
  turnState?: 'RECEIVED' | 'COMPLETED' | 'RETRYABLE' | 'INTERRUPTED';
  retryRunId?: string;
};
type Changes = Partial<Pick<Session, 'title' | 'mode' | 'resources'>>;

function AgentTranscript({
  id,
  refresh,
  canEdit,
  close,
  pending,
  retry,
  followUp,
}: {
  id: string;
  refresh: number;
  canEdit: boolean;
  close: () => void;
  pending: string;
  retry?: (prompt: string, runId: string) => void;
  followUp?: (prompt: string) => void;
}) {
  const history = useResource<ChatMessage[]>(
    id ? '/ai/conversations/' + id + '/messages' : null,
    2000,
    (rows) =>
      !pending &&
      !rows.some((row) => row.turnState === 'RECEIVED' && Date.now() - row.createdAt < 10 * 60_000),
  );
  const { reload } = history;
  const messages = history.error ? undefined : history.data;
  useEffect(() => {
    const refreshVisible = () => {
      if (!document.hidden) void reload();
    };
    window.addEventListener('online', refreshVisible);
    document.addEventListener('visibilitychange', refreshVisible);
    return () => {
      window.removeEventListener('online', refreshVisible);
      document.removeEventListener('visibilitychange', refreshVisible);
    };
  }, [reload]);
  useEffect(() => {
    if (refresh) void reload();
  }, [refresh, reload]);
  return (
    <>
      <ErrorBanner error={history.error} retry={reload} />
      {history.loading && id && <p className="field-note">正在读取消息…</p>}
      {!history.loading && !history.error && !history.data?.length && !pending && (
        <p className="agent-empty">可以直接提问，也可以先添加要关注的项目、仓库或服务器。</p>
      )}
      {messages?.map((item) => (
        <article className={'agent-message agent-message-' + item.role.toLowerCase()} key={item.id}>
          <strong>{item.role === 'USER' ? '你' : item.role === 'TOOL' ? '工具' : 'AI 助手'}</strong>
          {item.role === 'TOOL' ? (
            <AgentToolResult
              followUp={followUp}
              conversationId={id}
              content={item.content}
              id={item.id}
              canEdit={canEdit}
              openPage={close}
            />
          ) : (
            <div className="agent-text">{item.content}</div>
          )}
          {item.turnState === 'RECEIVED' && !pending && (
            <div className="field-note">
              尚未收到本轮结束回执。{' '}
              <button
                type="button"
                className="button small secondary"
                onClick={() => void reload()}
              >
                刷新回执
              </button>
            </div>
          )}
          {item.turnState === 'INTERRUPTED' && (
            <p className="field-note">本轮已中断，已登记的工具结果可在此查看。</p>
          )}
          {item.turnState === 'RETRYABLE' && item.retryRunId && (
            <button
              type="button"
              className="button small secondary"
              disabled={!retry}
              onClick={() => retry?.(item.content, item.retryRunId!)}
            >
              重试本轮消息
            </button>
          )}
        </article>
      ))}
      {pending && (
        <div role="status" className="agent-pending">
          正在处理你的消息…
        </div>
      )}
    </>
  );
}

const proposalStatus: Record<string, string> = {
  PENDING: '已过期',
  EXPIRED: '已过期',
  APPROVED: '已批准',
  REJECTED: '已拒绝',
  FAILED: '失败',
};
function AgentApprovals({
  id,
  open,
  canApprove,
  refresh,
  close,
  onDecided,
}: {
  id: string;
  open: boolean;
  canApprove: boolean;
  refresh: number;
  close: () => void;
  onDecided: () => void;
}) {
  const proposals = useResource<Proposal[]>(
    id ? '/ai/conversations/' + id + '/proposals' : null,
    open && id ? 5000 : 0,
  );
  const mine = proposals.error
    ? []
    : (proposals.data ?? []).filter((row) => row.conversationId === id);
  const pending = mine.some((row) => row.status === 'PENDING' && !row.scopeRevoked);
  const plan = useContext(ModuleContext);
  const hasServers = useModule('servers');
  const flows = useModule('flows');
  const servers = useResource<Server[]>(hasServers && pending && open ? '/servers' : null);
  const [busy, setBusy] = useState('');
  const [error, setError] = useState('');
  const { reload } = proposals;
  useEffect(() => {
    if (refresh) void reload();
  }, [refresh, reload]);
  async function decide(p: Proposal, decision: 'confirm' | 'reject') {
    if (busy) return;
    setBusy(p.id);
    setError('');
    try {
      await post('/ai/proposals/' + p.id + '/' + decision);
      onDecided();
    } catch (cause) {
      setError(message(cause));
    } finally {
      await reload();
      setBusy('');
    }
  }
  if (!id) return null;
  return (
    <>
      <ErrorBanner error={error || proposals.error} retry={reload} />
      {mine.map((p) => {
        const unavailable = plan && !plan.tools.includes(p.actionType);
        const waiting = p.status === 'PENDING' && p.expiresAt > Date.now();
        const graph = p.preview?.graphRun as { projectId?: string; id?: string } | undefined;
        return (
          <details key={p.id} className="agent-approval" open={waiting || undefined}>
            <summary>
              <ShieldCheck size={16} />
              {actionLabels[p.actionType] || p.actionType} ·{' '}
              {waiting ? '待批准' : (proposalStatus[p.status] ?? p.status)}
            </summary>
            <p className="field-note">{riskLabels[p.riskLevel] ?? p.riskLevel}</p>
            <ProposalPreview proposal={p} servers={servers.data ?? []} />
            {waiting && unavailable && <p className="field-note">所需模块已停用，无法批准操作。</p>}
            {waiting && (
              <div className="agent-actions">
                <button
                  type="button"
                  className="button small primary"
                  disabled={!!busy || !canApprove || p.scopeRevoked || !!unavailable}
                  onClick={() => void decide(p, 'confirm')}
                >
                  批准操作
                </button>
                <button
                  type="button"
                  className="button small secondary"
                  disabled={!!busy}
                  onClick={() => void decide(p, 'reject')}
                >
                  拒绝
                </button>
              </div>
            )}
            {p.taskId && (
              <a className="text-link" href={'#/tasks/' + p.taskId} onClick={close}>
                查看任务
              </a>
            )}
            {flows && graph?.id && graph.projectId && (
              <a
                className="text-link"
                href={'#/tasks/flows/' + graph.projectId + '/' + graph.id}
                onClick={close}
              >
                查看执行记录
              </a>
            )}
          </details>
        );
      })}
    </>
  );
}

export default function AgentPanel({
  templateRequest,
  user,
  open,
  close,
}: {
  templateRequest?: TemplateRequest;
  user: User;
  open: boolean;
  close: () => void;
}) {
  const storageKey = 'veyops:agent-session:' + user.id;
  const sessions = useResource<Session[]>('/ai/conversations');
  const provider = useResource<{ enabled: boolean; configured: boolean }[]>('/ai/providers');
  const [id, setId] = useState(() => sessionStorage.getItem(storageKey) || '');
  const [saved, setSaved] = useState<Session>();
  const [mode, setMode] = useState<AIMode>('READ_ONLY');
  const [resources, setResources] = useState<AgentResource[]>([]);
  const [drafts, setDrafts] = useState<Record<string, string>>({});
  const [historyOpen, setHistoryOpen] = useState(false);
  const [deleting, setDeleting] = useState<Session>();
  const [deleteError, setDeleteError] = useState('');
  const [rename, setRename] = useState<string | null>(null);
  const [sending, setSending] = useState('');
  const [saving, setSaving] = useState(false);
  const [error, setError] = useState('');
  const [refresh, setRefresh] = useState(0);
  const previouslyOpen = useRef(open);
  const reloadSessions = sessions.reload;
  const reloadProvider = provider.reload;
  useEffect(() => {
    if (open && !previouslyOpen.current) {
      setSaved(undefined);
      void reloadSessions();
      void reloadProvider();
    }
    previouslyOpen.current = open;
  }, [open, reloadProvider, reloadSessions]);
  const bottom = useRef<HTMLDivElement>(null);
  const editor = useRef<HTMLTextAreaElement>(null);
  const pendingTurn = useRef<{ session: string; prompt: string; id: string } | null>(null);
  const current = sessions.error
    ? undefined
    : sessions.data?.find((row) => row.id === id) || (saved?.id === id ? saved : undefined);
  const sessionMode = current?.mode ?? mode;
  const draftKey = id;
  const input = drafts[draftKey] ?? '';
  const disabled = !!sending || saving || sessions.loading || !!sessions.error;
  const available = !provider.error && !!provider.data?.some((p) => p.enabled && p.configured);
  const viewer = user.role === 'VIEWER';
  const modeInfo = modes.find((m) => m.value === sessionMode);
  const chosen = current?.resources ?? resources;
  const rows = sessions.error
    ? []
    : current && !sessions.data?.some((row) => row.id === current.id)
      ? [current, ...(sessions.data ?? [])]
      : (sessions.data ?? []);
  useEffect(() => {
    if (!id || sessions.loading || !sessions.data || sessions.error || saved?.id === id) return;
    if (!sessions.data.some((row) => row.id === id)) {
      setId(sessions.data[0]?.id ?? '');
      setRename(null);
      setDeleting(undefined);
    }
  }, [id, saved, sessions.data, sessions.error, sessions.loading]);
  useEffect(() => {
    if (current && id) sessionStorage.setItem(storageKey, id);
    else if (!id) sessionStorage.removeItem(storageKey);
  }, [storageKey, current, id]);
  useEffect(() => {
    if (open && (refresh || sending)) bottom.current?.scrollIntoView({ block: 'nearest' });
  }, [refresh, sending, open]);
  function select(next: string) {
    setId(next);
    setError('');
    setRename(null);
    setHistoryOpen(false);
    setMode('READ_ONLY');
    setResources([]);
  }
  const received = useRef<TemplateRequest | undefined>(undefined);
  useEffect(() => {
    if (!templateRequest || received.current === templateRequest || disabled) return;
    received.current = templateRequest;
    if (templateRequest.prompt.length > 8000 || drafts['']?.trim()) {
      setError(
        templateRequest.prompt.length > 8000
          ? '模板参数超出消息长度，请减少选择后重试。'
          : '新会话已有未发送内容，请先处理后再从模板打开。',
      );
      return;
    }
    select('');
    setSaved(undefined);
    setResources([{ kind: 'PROJECT', id: templateRequest.projectId }]);
    setDrafts((all) => ({ ...all, '': templateRequest.prompt }));
    editor.current?.focus();
  }, [templateRequest, disabled, drafts]);
  function prepareFollowUp(prompt: string) {
    if (input.trim()) {
      setError('输入框还有未发送的内容，处理后再修改草稿。');
      return;
    }
    setError('');
    setDrafts((all) => ({ ...all, [draftKey]: prompt }));
    editor.current?.focus();
  }
  async function newSession() {
    if (disabled) return;
    setSaving(true);
    setError('');
    try {
      const session = await post<Session>(
        '/ai/conversations',
        current ? { mode: 'READ_ONLY' } : { mode, resources },
      );
      setSaved(session);
      if (!current && input) setDrafts((all) => ({ ...all, '': '', [session.id]: input }));
      select(session.id);
      await sessions.reload();
      editor.current?.focus();
    } catch (cause) {
      setError(message(cause));
    } finally {
      setSaving(false);
    }
  }
  async function deleteSession() {
    if (!deleting || disabled) return;
    setSaving(true);
    setDeleteError('');
    try {
      await remove('/ai/conversations/' + deleting.id);
      setSaved(undefined);
      setDrafts((all) => {
        const next = { ...all };
        delete next[deleting.id];
        return next;
      });
      select(rows.find((row) => row.id !== deleting.id)?.id ?? '');
      setDeleting(undefined);
      await sessions.reload();
    } catch (cause) {
      setDeleteError(message(cause));
    } finally {
      setSaving(false);
    }
  }
  async function update(changes: Changes) {
    if (disabled) return;
    setError('');
    if (!current) {
      if (changes.mode) setMode(changes.mode);
      if (changes.resources) setResources(changes.resources);
      return;
    }
    setSaving(true);
    try {
      await api<Session>('/ai/conversations/' + current.id, {
        method: 'PATCH',
        body: JSON.stringify(changes),
      });
      setRename(null);
      await sessions.reload();
    } catch (cause) {
      setError(message(cause));
    } finally {
      setSaving(false);
    }
  }
  async function send(retryPrompt?: string, retryRunId?: string) {
    const prompt = retryPrompt ?? input.trim();
    if (!prompt || disabled || !available) return;
    setError('');
    setSending(prompt);
    let started = false;
    try {
      const session =
        current ??
        (await post<Session>('/ai/conversations', { title: prompt.slice(0, 60), mode, resources }));
      if (!current) {
        sessionStorage.setItem(storageKey, session.id);
        setSaved(session);
        setId(session.id);
        setDrafts((all) => ({ ...all, '': '', [session.id]: prompt }));
      }
      started = true;
      if (retryRunId) pendingTurn.current = { session: session.id, prompt, id: retryRunId };
      if (pendingTurn.current?.session !== session.id || pendingTurn.current.prompt !== prompt)
        pendingTurn.current = { session: session.id, prompt, id: graphKey('turn') };
      await post('/ai/chat', {
        conversationId: session.id,
        message: prompt,
        runId: pendingTurn.current.id,
      });
      pendingTurn.current = null;
      setDrafts((all) => (all[session.id]?.trim() === prompt ? { ...all, [session.id]: '' } : all));
    } catch (cause) {
      setError(message(cause));
    } finally {
      if (started) {
        setRefresh((n) => n + 1);
        await sessions.reload();
        setSaved(undefined);
      }
      setSending('');
      editor.current?.focus();
    }
  }
  return (
    <>
      <div className="agent-settings">
        <div className="agent-session-line">
          <button
            type="button"
            className="button secondary small"
            aria-expanded={historyOpen}
            aria-controls="agent-conversations"
            disabled={disabled}
            onClick={() => setHistoryOpen((open) => !open)}
          >
            <History size={15} /> 历史会话 <span>{rows.length}</span>
          </button>
          <button
            type="button"
            className="button secondary small add-action"
            disabled={disabled}
            onClick={() => void newSession()}
          >
            <MessageSquarePlus size={16} /> 新建会话
          </button>
        </div>
        {historyOpen && (
          <nav id="agent-conversations" className="agent-history" aria-label="历史会话">
            {rows.length ? (
              rows.map((row) => (
                <button
                  key={row.id}
                  type="button"
                  className="agent-history-item"
                  aria-current={row.id === id ? 'true' : undefined}
                  disabled={disabled}
                  onClick={() => select(row.id)}
                >
                  <span>{row.title}</span>
                  <small>{formatTime(row.updatedAt)}</small>
                </button>
              ))
            ) : (
              <p className="field-note">暂无历史会话</p>
            )}
          </nav>
        )}
        <div className="agent-current-session">
          <div className="agent-current-title">
            <span>当前会话</span>
            <strong>{current?.title ?? '新会话'}</strong>
          </div>
          {current && (
            <>
              <button
                type="button"
                className="icon-button"
                title="重命名会话"
                aria-label="重命名会话"
                disabled={disabled}
                onClick={() => setRename(rename === null ? current.title : null)}
              >
                <Pencil size={16} />
              </button>
              <DeleteIconButton
                label="删除当前会话"
                disabled={disabled}
                onClick={() => {
                  setDeleteError('');
                  setDeleting(current);
                }}
              />
            </>
          )}
        </div>
        {rename !== null && current && (
          <form
            className="agent-session-line"
            onSubmit={(e) => {
              e.preventDefault();
              if (rename.trim()) void update({ title: rename.trim() });
            }}
          >
            <input
              aria-label="会话名称"
              maxLength={100}
              value={rename}
              onChange={(e) => setRename(e.target.value)}
              autoFocus
              required
            />
            <button className="button small secondary" disabled={!rename.trim() || disabled}>
              保存
            </button>
            <button
              type="button"
              className="button small secondary"
              disabled={disabled}
              onClick={() => setRename(null)}
            >
              取消
            </button>
          </form>
        )}
        <div className="agent-mode-line">
          <label htmlFor="agent-mode">
            <ShieldCheck size={15} />
            会话权限
          </label>
          <select
            id="agent-mode"
            value={sessionMode}
            title={modeInfo?.description}
            disabled={disabled || viewer}
            onChange={(e) => void update({ mode: e.target.value as AIMode })}
          >
            {modes.map((m) => (
              <option key={m.value} value={m.value} disabled={viewer && m.value !== 'READ_ONLY'}>
                {m.name}
              </option>
            ))}
          </select>
        </div>
        {current?.effectiveMode && current.effectiveMode !== sessionMode ? (
          <p className="field-note">
            系统授权限制生效，当前按「{modes.find((m) => m.value === current.effectiveMode)?.name}
            」处理。
          </p>
        ) : null}
        {open && (
          <AgentResources
            key={current?.id ?? 'new'}
            resources={chosen}
            disabled={disabled}
            change={(next) => void update({ resources: next })}
          />
        )}
      </div>
      <div className="agent-log" aria-label="会话记录">
        <ErrorBanner error={sessions.error} retry={sessions.reload} />
        {open && !sessions.error && (
          <>
            <AgentTranscript
              key={current?.id ?? 'new'}
              id={current?.id ?? ''}
              refresh={refresh}
              canEdit={!viewer}
              close={close}
              pending={sending}
              retry={!disabled && available ? send : undefined}
              followUp={!disabled && !viewer ? prepareFollowUp : undefined}
            />
            <AgentApprovals
              onDecided={() => setRefresh((n) => n + 1)}
              key={'proposals-' + (current?.id ?? '')}
              id={current?.id ?? ''}
              open={open}
              canApprove={!viewer && current?.effectiveMode !== 'READ_ONLY'}
              refresh={refresh}
              close={close}
            />
          </>
        )}
        <div ref={bottom} />
      </div>
      <form
        className="agent-composer"
        onSubmit={(e) => {
          e.preventDefault();
          void send();
        }}
      >
        <ErrorBanner
          error={error || provider.error}
          retry={provider.error ? provider.reload : undefined}
        />
        {!provider.loading && !provider.error && !available && (
          <p className="field-note">
            尚未启用模型连接。
            {user.role === 'ADMIN' && (
              <a href="#/settings" onClick={close}>
                前往系统设置
              </a>
            )}
          </p>
        )}
        <textarea
          ref={editor}
          aria-label="发送给 AI 助手的消息"
          placeholder="向 AI 助手提问…"
          value={input}
          maxLength={8000}
          rows={3}
          disabled={disabled || (!!id && !current)}
          onChange={(e) => {
            const text = e.target.value;
            setDrafts((all) => ({ ...all, [draftKey]: text }));
          }}
          onKeyDown={(e) => {
            if (e.key === 'Enter' && (e.ctrlKey || e.metaKey) && !e.nativeEvent.isComposing) {
              e.preventDefault();
              void send();
            }
          }}
        />
        <div className="agent-send-row">
          <span>Ctrl / ⌘ + Enter 发送</span>
          <button
            className="button primary small"
            disabled={disabled || !available || !input.trim()}
          >
            <Send size={15} />
            {sending ? '处理中…' : '发送'}
          </button>
        </div>
      </form>
      {deleting && (
        <Confirm
          title="删除会话？"
          description="会话消息将被删除，待确认的操作将被拒绝。已创建的任务仍可在任务中心查看。"
          detail={<p className="agent-delete-title">{deleting.title}</p>}
          error={deleteError}
          destructive
          label="删除会话"
          busy={saving}
          onClose={() => setDeleting(undefined)}
          onConfirm={() => void deleteSession()}
        />
      )}
    </>
  );
}
