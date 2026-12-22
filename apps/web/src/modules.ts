import { createContext, useContext, useEffect, useRef } from 'react';
import { refreshResourceLists, useResource } from './api';

export interface ModuleSelection {
  revision: number;
  enabled: string[];
  installed: string[];
  navigation: string[];
  resourceKinds: string[];
  tools: string[];
  missingOptional: Record<string, string[]>;
  availability: Record<string, { state: string; advice?: string }>;
}

// A null plan identifies the frozen migration host. The modular host mounts
// pages only after its authenticated selection has loaded.
export const ModuleContext = createContext<ModuleSelection | null>(null);
export function useModule(name: string) {
  const plan = useContext(ModuleContext);
  return plan === null || plan.enabled.includes(name);
}

const signal = 'veyops:modules-updated';
export function refreshModules() {
  refreshResourceLists('/modules', '/modules/manage');
  // Broadcast invalidation only. Each tab must use its own session to read
  // the actual plan. Polling and focus also cover changes by other users.
  try {
    localStorage.setItem(signal, String(Date.now()));
  } catch {
    /* Private browsing */
  }
}

export function useModuleSelection(signedIn: boolean, projectId?: string) {
  const snapshot = useResource<ModuleSelection>(signedIn ? '/modules' : null);
  const { reload, data } = snapshot;
  const selection = data?.enabled.join(',');
  const previous = useRef<string | undefined>(undefined);
  useEffect(() => {
    const changed =
      previous.current !== undefined && selection !== undefined && previous.current !== selection;
    previous.current = selection;
    if (!changed) return;
    const base = '/projects/' + projectId;
    refreshResourceLists(
      '/modules',
      '/dashboard',
      '/modules/manage',
      '/project-catalog',
      '/access/workspace',
      '/tasks',
      '/nodes',
      '/node-groups',
      ...(projectId
        ? [
            base + '/workspace',
            base + '/execution-graph/catalog',
            base + '/execution-graph/draft/templates/catalog',
            base + '/workspace/operations',
            base + '/workspace/resources',
          ]
        : []),
    );
  }, [selection, projectId]);
  const active = !!data && signedIn;
  useEffect(() => {
    if (!active) return;
    const update = () => {
      if (!document.hidden) void reload();
    };
    const receive = (e: StorageEvent) => {
      if (e.key === signal) void reload();
    };
    const timer = window.setInterval(update, 5000);
    document.addEventListener('visibilitychange', update);
    window.addEventListener('focus', update);
    window.addEventListener('storage', receive);
    return () => {
      window.clearInterval(timer);
      document.removeEventListener('visibilitychange', update);
      window.removeEventListener('focus', update);
      window.removeEventListener('storage', receive);
    };
  }, [active, reload]);
  return snapshot;
}

// Preserve the address for disabled bookmarks. Ordinary task history and
// the project overview remain readable independently of control providers.
const areas: Record<string, string> = {
  'service-management': 'monitor',
  'service-monitor': 'monitor',
  projects: 'projects',
  views: 'projects',
  nodes: 'nodes',
  servers: 'servers',
  targets: 'servers',
  credentials: 'credentials',
  operations: 'operations',
  commands: 'operations',
  plans: 'operations',
  images: 'containers',
  registries: 'containers',
  approvals: 'delivery',
  builds: 'delivery',
  artifacts: 'delivery',
  deployments: 'delivery',
  notifications: 'notifications',
  ai: 'ai',
};
export function missingModule(plan: ModuleSelection | null, path: string, params: URLSearchParams) {
  if (!plan) return;
  const [, root = '', section, tab] = path.split('/');
  const need = [areas[root]];
  if (path === '/settings/smtp' || path === '/account/notifications') need.push('notifications');
  if (root === 'projects' && tab === 'monitors') need.push('monitor', 'delivery');
  if (path === '/settings/git-sources') need.push('delivery');
  if (path === '/tasks/schedules') need.push('operations');
  if (
    (root === 'tasks' && section === 'flows') ||
    (root === 'projects' && ['execution-graph', 'operations', 'triggers'].includes(tab ?? ''))
  )
    need.push('flows');
  if (
    root === 'projects' &&
    [
      'delivery',
      'services',
      'repositories',
      'artifacts',
      'environments',
      'environment-sets',
    ].includes(tab ?? '')
  )
    need.push('delivery');
  if (path === '/operations/ai' || (root === 'projects' && tab === 'ai')) need.push('ai');
  if (path === '/nodes' && params.get('tab') === 'gateways') need.push('https');
  if (path === '/nodes' && params.get('tab') === 'dynamic') need.push('actions');
  if (path === '/nodes' && params.get('tab') === 'connectors') {
    const protocol = params.get('protocol');
    if (protocol === 'wss' || protocol === 'mqtt') need.push(protocol);
    else if (!plan.enabled.includes('wss')) need.push('mqtt');
  }
  return need.find((id) => id && !plan.enabled.includes(id));
}
