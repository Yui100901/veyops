import { useEffect, useState } from 'react';
import { api } from '../../../api';
import type { VariableSnapshot } from './EnvironmentVariables';

export type EnvironmentSet = VariableSnapshot<number> & { name: string };

export function useEnvironmentSetVariables(projectPath: string, setKey: string) {
  const [result, setResult] = useState<{
    key: string;
    sets: Map<string, EnvironmentSet | undefined>;
  }>();
  const key = `${projectPath}:${setKey}`;
  useEffect(() => {
    if (!setKey) return;
    const controller = new AbortController();
    const ids = setKey.split(',');
    void Promise.all(
      ids.map(async (id) => {
        try {
          const data = await api<EnvironmentSet>(
            `${projectPath}/environment-sets/${encodeURIComponent(id)}`,
            {
              signal: controller.signal,
            },
          );
          return [id, data] as const;
        } catch {
          return [id, undefined] as const;
        }
      }),
    ).then((entries) => {
      if (!controller.signal.aborted) setResult({ key, sets: new Map(entries) });
    });
    return () => controller.abort();
  }, [key, projectPath, setKey]);
  return result?.key === key ? result.sets : undefined;
}
