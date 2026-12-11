import { isNodeTerminal } from './graph-run-lifecycle';

interface Parent {
  id: string;
  status: string;
  when?: string;
  match?: string;
  continue: boolean;
}
type Decision = { state: 'skip'; parent: string } | { state: 'wait' | 'ready' };

export async function localJoin(parents: Parent[]): Promise<Decision> {
  const failed = parents.find(
    (p) =>
      isNodeTerminal(p.status) &&
      (p.when === 'PARTIAL_SUCCESS'
        ? p.status !== 'PARTIAL_FAILED' || p.match !== p.when
        : p.status !== 'SUCCESS' && !(p.status === 'FAILED' && !p.when && p.continue)),
  );
  if (failed) return { state: 'skip', parent: failed.id };
  return { state: parents.some((p) => !isNodeTerminal(p.status)) ? 'wait' : 'ready' };
}
