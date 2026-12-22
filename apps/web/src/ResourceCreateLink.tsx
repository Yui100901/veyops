import {
  createContext,
  useContext,
  useEffect,
  useRef,
  type ComponentProps,
  type ReactNode,
} from 'react';
import { ModuleContext, missingModule } from './modules';
import { Plus } from 'lucide-react';
import type { User } from './models';

const CreationContext = createContext<{
  role: User['role'];
  watch: (href: string, refresh: () => void) => void;
} | null>(null);

export function useResourceRole() {
  return useContext(CreationContext)?.role;
}

export function ResourceNavigationProvider({
  role,
  children,
}: {
  role: User['role'];
  children: ReactNode;
}) {
  const pending = useRef(new Map<string, () => void>());
  useEffect(() => {
    let scheduled = 0;
    const clear = () => {
      window.cancelAnimationFrame(scheduled);
      scheduled = 0;
      pending.current.clear();
    };
    const refresh = () => {
      if (document.hidden || scheduled || !pending.current.size) return;
      scheduled = window.requestAnimationFrame(() => {
        scheduled = 0;
        for (const reload of pending.current.values()) reload();
      });
    };
    window.addEventListener('focus', refresh);
    document.addEventListener('visibilitychange', refresh);
    window.addEventListener('hashchange', clear);
    return () => {
      window.removeEventListener('focus', refresh);
      document.removeEventListener('visibilitychange', refresh);
      window.removeEventListener('hashchange', clear);
      clear();
    };
  }, []);
  return (
    <CreationContext.Provider
      value={{ role, watch: (href, refresh) => pending.current.set(href, refresh) }}
    >
      {children}
    </CreationContext.Provider>
  );
}

export function ResourceCreateLink({
  href,
  children,
  onReturn,
  adminOnly = false,
  onClick,
  onAuxClick,
  className,
  ...props
}: Omit<ComponentProps<'a'>, 'href'> & {
  href: string;
  children: ReactNode;
  onReturn?: () => void;
  adminOnly?: boolean;
}) {
  const workspace = useContext(CreationContext);
  const plan = useContext(ModuleContext);
  const [path, query] = href.replace(/^#/, '').split('?');
  if (missingModule(plan, path, new URLSearchParams(query))) return null;
  if (!workspace || workspace.role === 'VIEWER' || (adminOnly && workspace.role !== 'ADMIN'))
    return null;
  const watch = () => {
    if (onReturn) workspace.watch(href, onReturn);
  };
  return (
    <a
      {...props}
      className={['button secondary small add-action', className].filter(Boolean).join(' ')}
      href={href}
      target="_blank"
      rel="noopener noreferrer"
      title="在新标签页打开，保留当前填写内容"
      onClick={(event) => {
        watch();
        onClick?.(event);
      }}
      onAuxClick={(event) => {
        if (event.button === 1) watch();
        onAuxClick?.(event);
      }}
    >
      <Plus size={14} aria-hidden="true" /> {children}
    </a>
  );
}
