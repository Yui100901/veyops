import type {
  GraphCanvas,
  GraphEdge,
  GraphNode,
} from '../execution-graphs/execution-graph-definition';
import type { CommandParameterDto } from '../command-center/command-parameters';
import {
  legacyOperationChain,
  type LegacyOperationSteps,
  type OperationChain,
} from './operation-chain';

export const unmatchedOperationCommand =
  "printf '%s\\n' '没有匹配的目标系统或包管理器' >&2; exit 1";

type OperationPlanSource = Partial<LegacyOperationSteps> & {
  canvas?: GraphCanvas;
  chain?: OperationChain;
  parameters?: CommandParameterDto[];
};

/** Older plan versions remain readable without rewriting their immutable task snapshots. */
export function operationPlanCanvas(source: OperationPlanSource): GraphCanvas {
  if (source.canvas) return source.canvas;
  const chain = source.chain ?? legacyOperationChain({ ...source, steps: source.steps ?? [] });
  const start = chain.nodes.find(({ type }) => type === 'START');
  const end = chain.nodes.find(({ type }) => type === 'END');
  if (!start || !end)
    return { model: 'FLOW_V2', nodes: [], edges: [], endpoints: [], templates: [] };

  const oldEnds = new Set(chain.nodes.filter(({ type }) => type === 'END').map(({ id }) => id));
  const used = new Set(chain.nodes.map(({ id }) => id));
  const identity = (prefix: string) => {
    let suffix = 1;
    while (used.has(`${prefix}-${suffix}`)) suffix++;
    const id = `${prefix}-${suffix}`;
    used.add(id);
    return id;
  };
  const parameters = source.parameters ?? [];
  const variable = (name: string) => 'OP_PARAM_' + name;
  const bindings = parameters
    .map(({ name }) => `export VEYOPS_PARAM_${name}="\${${variable(name)}:-}"\n`)
    .join('');
  const outgoing = new Map<string, OperationChain['edges']>();
  for (const edge of chain.edges) {
    const links = outgoing.get(edge.from) ?? [];
    links.push(edge);
    outgoing.set(edge.from, links);
  }
  const to = (id: string) => (oldEnds.has(id) ? end.id : id);
  const nodes: GraphNode[] = [];
  const edges: GraphEdge[] = [];
  const position = ({ x, y }: Pick<OperationChain['nodes'][number], 'x' | 'y'>) => ({
    x: Math.round(x),
    y: Math.round(y),
  });
  let unmatched: string | undefined;
  const defaultBranch = () => {
    if (unmatched) return unmatched;
    unmatched = identity('unmatched-target');
    nodes.push({
      id: unmatched,
      name: '目标系统不受支持',
      type: 'FUNCTION',
      operation: 'SHELL',
      shell: { command: unmatchedOperationCommand },
      position: { x: Math.round(end.x), y: Math.round(end.y) + 100 },
    });
    edges.push({ from: unmatched, to: end.id });
    return unmatched;
  };
  for (const node of chain.nodes) {
    if (node.type === 'END' && node.id !== end.id) continue;
    const base = { id: node.id, name: node.name.slice(0, 100), position: position(node) };
    const links = outgoing.get(node.id) ?? [];
    if (node.type === 'CONDITION') {
      const cases = links.flatMap((edge) =>
        edge.when === undefined ? [] : [edge as Required<typeof edge>],
      );
      const fallback = links.find((edge) => edge.when === undefined);
      let id = node.id;
      // Previous plans allowed more cases than a single shared graph condition. Chain
      // the default exits so all explicit matches keep their original destinations.
      for (let i = 0; i < cases.length; i += 10) {
        const next = cases.slice(i, i + 10);
        const matches = next.map(({ when }, index) => ({ id: `match-${index + 1}`, value: when }));
        nodes.push({
          ...base,
          id,
          type: 'CONDITION',
          branch: { targetFact: node.fact, cases: matches },
          position: { x: base.position.x, y: base.position.y + (i / 10) * 100 },
        });
        for (const [index, match] of matches.entries())
          edges.push({ from: id, to: to(next[index]!.to), when: `CASE:${match.id}` });
        const other =
          i + 10 < cases.length
            ? identity('condition-next')
            : fallback
              ? to(fallback.to)
              : defaultBranch();
        edges.push({ from: id, to: other, when: 'DEFAULT' });
        id = other;
      }
      continue;
    }
    if (node.type === 'COMMAND')
      nodes.push({
        ...base,
        type: 'FUNCTION',
        operation: 'SHELL',
        shell: {
          command: bindings + node.command,
          timeout: node.timeout,
          continueOnFailure: node.failurePolicy === 'CONTINUE',
        },
      });
    else if (node.type === 'START')
      nodes.push({
        ...base,
        type: 'START',
        ...(parameters.length && {
          start: {
            variables: parameters.map(({ name, defaultValue }) => ({
              key: variable(name),
              value: String(defaultValue ?? ''),
              allowOverride: true,
            })),
          },
        }),
      });
    else nodes.push({ ...base, type: 'END', finish: { workspaceRetention: 'KEEP_ON_FAILURE' } });
    for (const edge of links) edges.push({ from: edge.from, to: to(edge.to) });
  }
  return {
    model: 'FLOW_V2',
    nodes,
    edges,
    endpoints: [{ startId: start.id, endId: end.id }],
    templates: [],
  };
}
