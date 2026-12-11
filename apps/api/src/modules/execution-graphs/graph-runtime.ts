import { CompiledQuery, type Transaction } from 'kysely';
import type { Database } from '../../core/database/schema';
import { spawn } from 'node:child_process';
import { isAbsolute } from 'node:path';
import { createInterface } from 'node:readline';
import { branchMatch, flowSelection } from './graph-run-lifecycle';
import type { GraphEdge, GraphFlow } from './execution-graph-definition';

interface GraphWrite {
  sql: string;
  keys: string[];
}
type Writer = (write: GraphWrite) => Promise<number>;
export type NativeGraph = <T>(request: object, write?: Writer) => Promise<T>;

export function graphWriter(tx: Transaction<Database>, values: Record<string, unknown>): Writer {
  return async ({ sql, keys }) => {
    const parameters = keys.map((key) => {
      if (!Object.hasOwn(values, key)) throw new Error('执行图事务参数缺失');
      return values[key];
    });
    const result = await tx.executeQuery(CompiledQuery.raw(sql, parameters));
    return Number(result.numAffectedRows);
  };
}

// One helper per transaction/pass. Only routing and status facts cross this pipe.
export async function withGraphRuntime<T>(work: (native?: NativeGraph) => Promise<T>): Promise<T> {
  const binary = process.env.VEYOPS_GRAPH_GO_BINARY;
  if (!binary) return work();
  if (!isAbsolute(binary)) throw new Error('Go 执行图程序需要使用绝对路径');
  const child = spawn(binary, ['graph-runtime'], {
    windowsHide: true,
    stdio: ['pipe', 'pipe', 'ignore'],
  });
  child.on('error', () => child.stdout.destroy());
  child.stdin.on('error', () => child.stdout.destroy());
  const lines = createInterface({ input: child.stdout, crlfDelay: Infinity })[
    Symbol.asyncIterator
  ]();
  try {
    return await work(async <R>(request: object, write?: Writer) => {
      const timer = setTimeout(() => child.kill('SIGKILL'), 10000);
      try {
        child.stdin.write(JSON.stringify(request) + '\n');
        while (true) {
          const line = await lines.next();
          if (line.done) throw new Error('Go 执行图状态回执不完整');
          const reply = JSON.parse(line.value);
          if (!reply?.write) return reply as R;
          if (!write) throw new Error('执行图操作缺少事务');
          const affected = await write(reply.write);
          child.stdin.write(JSON.stringify({ affected }) + '\n');
        }
      } finally {
        clearTimeout(timer);
      }
    });
  } finally {
    child.stdin.end();
    child.kill();
  }
}

export async function runtimeSelection(
  native: NativeGraph | undefined,
  ...args: Parameters<typeof flowSelection>
): Promise<ReturnType<typeof flowSelection>> {
  if (!native) return flowSelection(...args);
  const [flow, inputs, bindings] = args;
  const matches = new Map<string, NonNullable<GraphEdge['when']>>();
  const deferred = new Map<string, unknown>();
  const nodes = flow.nodes.map((node) => {
    try {
      const match = branchMatch(flow, node, inputs, bindings);
      if (match !== undefined) matches.set(node.id, match);
      return { id: node.id, type: node.type, match };
    } catch (error) {
      // Binding errors on a discarded branch do not affect the selected run.
      deferred.set(node.id, error);
      return { id: node.id, type: node.type };
    }
  });
  const routing = await native<{
    order: string[];
    selected: string[];
    incoming: Record<string, number[]>;
  }>({ op: 'select', nodes, edges: flow.edges });
  const byId = new Map(flow.nodes.map((node) => [node.id, node]));
  const selected = new Set(routing.selected);
  const incoming = new Map<string, GraphFlow['edges']>();
  const ordered = routing.order.map((id) => {
    const node = byId.get(id);
    if (!node) throw new Error('Go 返回了未发布的运行节点');
    if (!selected.has(id)) matches.delete(id);
    else if (deferred.has(id)) throw deferred.get(id);
    incoming.set(
      id,
      (routing.incoming[id] ?? []).map((i) => flow.edges[i]!),
    );
    return node;
  });
  return { ordered, selected, matches, incoming };
}
