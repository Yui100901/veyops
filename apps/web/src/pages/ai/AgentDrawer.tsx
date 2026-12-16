import { lazy, Suspense, useEffect, useLayoutEffect, useRef, useState } from 'react';
import { Bot, PanelRightClose } from 'lucide-react';
import type { User } from '../../models';
import './agent-drawer.css';
import type { TemplateRequest } from './agent-template';

const AgentPanel = lazy(() => import('./AgentPanel'));

export default function AgentDrawer({ user }: { user: User }) {
  const [request, setRequest] = useState<TemplateRequest>();
  const [open, setOpen] = useState(false);
  const [visited, setVisited] = useState(false);
  const launch = useRef<HTMLButtonElement>(null);
  const hide = useRef<HTMLButtonElement>(null);
  function show() {
    setVisited(true);
    setOpen(true);
  }
  function close() {
    setOpen(false);
  }
  useEffect(() => {
    function openAgent(event: Event) {
      if (
        event instanceof CustomEvent &&
        typeof event.detail?.prompt === 'string' &&
        typeof event.detail.projectId === 'string'
      )
        setRequest(event.detail);
      show();
    }
    window.addEventListener('veyops:open-agent', openAgent);
    return () => window.removeEventListener('veyops:open-agent', openAgent);
  }, []);
  useLayoutEffect(() => {
    if (visited) (open ? hide : launch).current?.focus({ preventScroll: true });
  }, [open, visited]);
  return (
    <>
      <button
        type="button"
        className="agent-launch"
        hidden={open}
        ref={launch}
        onClick={show}
        aria-label="展开 AI 助手"
        title="展开 AI 助手"
        aria-expanded={open}
        aria-controls="agent-drawer"
      >
        <Bot size={20} />
        <span>AI 助手</span>
      </button>
      {visited && (
        <aside
          id="agent-drawer"
          className="agent-drawer"
          hidden={!open}
          aria-label="系统 AI 助手"
          onKeyDown={(e) => {
            if (e.target instanceof Element && e.target.closest('dialog[open]')) return;
            if (e.key === 'Escape' && !e.defaultPrevented) {
              e.stopPropagation();
              close();
            }
          }}
        >
          <header className="agent-heading">
            <Bot size={21} />
            <h2>AI 助手</h2>
            <button
              ref={hide}
              type="button"
              className="icon-button"
              onClick={close}
              title="收起 AI 助手"
              aria-label="收起 AI 助手"
            >
              <PanelRightClose size={19} />
            </button>
          </header>
          <Suspense
            fallback={
              <p className="agent-loading" role="status">
                正在打开会话…
              </p>
            }
          >
            <AgentPanel templateRequest={request} user={user} open={open} close={close} />
          </Suspense>
        </aside>
      )}
    </>
  );
}
