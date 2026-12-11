import { spawn } from 'node:child_process';
import { isAbsolute } from 'node:path';
import { createInterface } from 'node:readline';
import { isNodeTerminal } from './graph-run-lifecycle';

interface Parent {
  id: string;
  status: string;
  when?: string;
  match?: string;
  continue: boolean;
}
type Decision = { state: 'skip'; parent: string } | { state: 'wait' | 'ready' };
export type GraphJoin = (parents: Parent[]) => Promise<Decision>;

async function localJoin(parents: Parent[]): Promise<Decision> {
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

export async function withGraphJoin<T>(work: (join: GraphJoin) => Promise<T>): Promise<T> {
  const binary = process.env.VEYOPS_GRAPH_GO_BINARY;
  if (!binary) return work(localJoin);
  if (!isAbsolute(binary)) throw new Error('Go 执行图程序需要使用绝对路径');
  const start = () => {
    const child = spawn(binary, ['graph-join'], {
      windowsHide: true,
      stdio: ['pipe', 'pipe', 'ignore'],
    });
    child.on('error', () => child.stdout.destroy());
    child.stdin.on('error', () => child.stdout.destroy());
    const lines = createInterface({ input: child.stdout, crlfDelay: Infinity })[
      Symbol.asyncIterator
    ]();
    return { child, lines };
  };
  let worker: ReturnType<typeof start> | undefined;
  try {
    return await work(async (parents) => {
      if (!parents.length) return { state: 'ready' };
      const { child, lines } = (worker ??= start());
      const timer = setTimeout(() => child.kill(), 10_000);
      try {
        child.stdin.write(JSON.stringify(parents) + '\n');
        const line = await lines.next();
        if (!line.done) {
          const decision = JSON.parse(line.value) as Decision;
          if (
            decision.state === 'wait' ||
            decision.state === 'ready' ||
            (decision.state === 'skip' && parents.some((p) => p.id === decision.parent))
          )
            return decision;
        }
        throw new Error('无法确认执行图汇合状态');
      } finally {
        clearTimeout(timer);
      }
    });
  } finally {
    worker?.child.stdin.end();
    worker?.child.kill();
  }
}
