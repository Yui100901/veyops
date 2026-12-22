import { createContext, useContext } from 'react';

export interface ModuleSelection {
  enabled: string[];
  navigation: string[];
}

// A null plan identifies the frozen migration host. The modular host mounts
// pages only after its authenticated selection has loaded.
export const ModuleContext = createContext<ModuleSelection | null>(null);

export function useModule(name: string) {
  const plan = useContext(ModuleContext);
  return plan === null || plan.enabled.includes(name);
}
