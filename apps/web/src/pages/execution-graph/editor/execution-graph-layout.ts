import { orderedNodes } from '../execution-graph-definition';
import type { GraphEdge, GraphFlow, GraphNode } from '../execution-graph-definition';

export type Point = { x: number; y: number };

export const cardWidth = 154;
export const cardHeight = 60;
export const columnGap = 76;
export const rowGap = 34;
export const margin = 18;

type Edge = GraphEdge & { index: number };
type Group = { nodes: GraphNode[]; edges: Edge[] };
type Slot = { node?: GraphNode; previous: Slot[]; next: Slot[]; index: number; y: number };
type Waypoints = ReadonlyMap<number, readonly Point[]>;

function connectedGroups(flow: GraphFlow) {
  const neighbors = new Map(flow.nodes.map(({ id }) => [id, new Set<string>()]));
  const edges = flow.edges.flatMap((edge, index) => {
    const from = neighbors.get(edge.from);
    const to = neighbors.get(edge.to);
    if (!from || !to) return [];
    from.add(edge.to);
    to.add(edge.from);
    return [{ ...edge, index }];
  });
  const groups: Group[] = [];
  const byNode = new Map<string, Group>();
  // Start order determines the order of the groups even if their other nodes are interleaved.
  const seeds = [...flow.nodes.filter(({ type }) => type === 'START'), ...flow.nodes];
  for (const { id } of seeds) {
    if (byNode.has(id)) continue;
    const group: Group = { nodes: [], edges: [] };
    groups.push(group);
    const pending = [id];
    byNode.set(id, group);
    for (const key of pending) {
      for (const neighbor of neighbors.get(key)!) {
        if (byNode.has(neighbor)) continue;
        byNode.set(neighbor, group);
        pending.push(neighbor);
      }
    }
  }
  for (const node of orderedNodes(flow)) byNode.get(node.id)!.nodes.push(node);
  for (const edge of edges) byNode.get(edge.from)!.edges.push(edge);
  return groups;
}

function average(slots: Slot[], value: (slot: Slot) => number, fallback: number) {
  return slots.length
    ? slots.reduce((total, slot) => total + value(slot), 0) / slots.length
    : fallback;
}

function orderLayer(layer: Slot[], direction: 'previous' | 'next') {
  const ranked = layer.map((slot) => ({
    slot,
    rank: average(slot[direction], (neighbor) => neighbor.index, slot.index),
  }));
  ranked.sort((a, b) => a.rank - b.rank || a.slot.index - b.slot.index);
  ranked.forEach(({ slot }, index) => {
    slot.index = index;
    layer[index] = slot;
  });
}

const radius = (slot: Slot) => (slot.node ? cardHeight / 2 : 2);
const spacing = (a: Slot, b: Slot) => radius(a) + radius(b) + (a.node && b.node ? rowGap : 12);

function occupiedHeight(layer: Slot[]) {
  return (
    radius(layer[0]!) +
    layer.slice(1).reduce((sum, slot, index) => sum + spacing(layer[index]!, slot), 0) +
    radius(layer.at(-1)!)
  );
}

function alignLayer(layer: Slot[], direction: 'previous' | 'next', height: number) {
  let bottom = height - radius(layer.at(-1)!);
  const limits: number[] = [];
  for (let index = layer.length - 1; index >= 0; index--) {
    const slot = layer[index]!;
    limits[index] = bottom;
    if (index) bottom -= spacing(layer[index - 1]!, slot);
  }
  layer.forEach((slot, index) => {
    const previous = layer[index - 1];
    const top = previous ? previous.y + spacing(previous, slot) : radius(slot);
    const ideal = average(slot[direction], (neighbor) => neighbor.y, slot.y);
    slot.y = Math.max(top, Math.min(limits[index]!, Math.round(ideal)));
  });
}

function layoutGroup(
  { nodes, edges }: Group,
  top: number,
  points: Map<string, Point>,
  waypoints: Map<number, Point[]>,
) {
  const predecessors = new Map(nodes.map(({ id }) => [id, [] as string[]]));
  for (const { from, to } of edges) predecessors.get(to)!.push(from);
  const columns = new Map<string, number>();
  const slots = new Map<string, Slot>();
  const layers: Slot[][] = [];
  function addSlot(column: number, node?: GraphNode) {
    const layer = (layers[column] ??= []);
    const slot: Slot = { node, previous: [], next: [], index: layer.length, y: 0 };
    layer.push(slot);
    return slot;
  }
  for (const node of nodes) {
    // Drafts can be incomplete or cyclic. Use only predecessors already placed.
    const column = Math.max(
      0,
      ...predecessors.get(node.id)!.map((id) => (columns.get(id) ?? -1) + 1),
    );
    columns.set(node.id, column);
    slots.set(node.id, addSlot(column, node));
  }
  const bypasses = new Map<number, { column: number; slot: Slot }[]>();
  let remaining = 16000;
  for (const { from, to, index } of edges) {
    const source = columns.get(from)!;
    const target = columns.get(to)!;
    const skipped = target - source - 1;
    if (skipped < 0 || skipped > remaining) continue;
    remaining -= skipped;
    const bypass = [];
    let previous = slots.get(from)!;
    for (let column = source + 1; column < target; column++) {
      const slot = addSlot(column);
      previous.next.push(slot);
      slot.previous.push(previous);
      bypass.push({ column, slot });
      previous = slot;
    }
    const end = slots.get(to)!;
    previous.next.push(end);
    end.previous.push(previous);
    if (bypass.length) bypasses.set(index, bypass);
  }

  const backwards = layers.slice().reverse();
  // Neighbor ordering in both directions reduces crossings on fork and join sides.
  for (let sweep = 0; sweep < 3; sweep++) {
    layers.forEach((layer) => orderLayer(layer, 'previous'));
    backwards.forEach((layer) => orderLayer(layer, 'next'));
  }
  const height = Math.max(...layers.map(occupiedHeight));
  for (const layer of layers) {
    let y = (height - occupiedHeight(layer)) / 2 + radius(layer[0]!);
    layer.forEach((slot, index) => {
      if (index) y += spacing(layer[index - 1]!, slot);
      slot.y = y;
    });
  }
  layers.forEach((layer) => alignLayer(layer, 'previous', height));
  backwards.forEach((layer) => alignLayer(layer, 'next', height));

  const xAt = (column: number) => margin + column * (cardWidth + columnGap);
  for (const [id, slot] of slots)
    points.set(id, { x: xAt(columns.get(id)!), y: Math.round(top + slot.y - radius(slot)) });
  for (const [index, bypass] of bypasses)
    waypoints.set(
      index,
      bypass.map(({ column, slot }) => ({
        x: xAt(column) + cardWidth / 2,
        y: Math.round(top + slot.y),
      })),
    );
  return { width: xAt(layers.length - 1) + cardWidth - margin, height };
}

function layoutBounds(points: ReadonlyMap<string, Point>, waypoints: Waypoints) {
  let width = cardWidth + 2 * margin;
  let height = cardHeight + 2 * margin;
  for (const { x, y } of points.values()) {
    width = Math.max(width, x + cardWidth + margin);
    height = Math.max(height, y + cardHeight + margin);
  }
  for (const bypass of waypoints.values())
    for (const { y } of bypass) height = Math.max(height, y + margin);
  return { points, waypoints, width, height };
}

type Layout = ReturnType<typeof layoutBounds>;

function overrideLayout(layout: Layout, edges: GraphEdge[], overrides: Map<string, Point>) {
  if (!overrides.size) return layout;
  const points = new Map(layout.points);
  overrides.forEach((point, id) => points.set(id, point));
  const moved = [...overrides.values()];
  const waypoints = new Map(layout.waypoints);
  for (const [index, bypass] of waypoints) {
    const { from, to } = edges[index]!;
    if (
      overrides.has(from) ||
      overrides.has(to) ||
      bypass.some(({ x, y }) =>
        moved.some(
          (point) =>
            point.x < x + cardWidth / 2 + 5 &&
            point.x + cardWidth > x - cardWidth / 2 - 5 &&
            point.y < y + 4 &&
            point.y + cardHeight > y - 4,
        ),
      )
    )
      waypoints.delete(index);
  }
  return layoutBounds(points, waypoints);
}

export function layoutGraph(flow: GraphFlow, autoLayout = false) {
  const points = new Map<string, Point>();
  const waypoints = new Map<number, Point[]>();
  const loose: GraphNode[] = [];
  let top = margin;
  let usedWidth = 0;
  for (const group of connectedGroups(flow)) {
    if (!group.edges.length && group.nodes[0]!.type !== 'START') {
      loose.push(group.nodes[0]!);
      continue;
    }
    const { width, height } = layoutGroup(group, top, points, waypoints);
    top += height + rowGap;
    usedWidth = Math.max(usedWidth, width);
  }
  const columns = usedWidth
    ? Math.min(4, Math.floor((usedWidth + columnGap) / (cardWidth + columnGap)))
    : 4;
  loose.forEach(({ id }, index) =>
    points.set(id, {
      x: margin + (index % columns) * (cardWidth + columnGap),
      y: top + Math.floor(index / columns) * (cardHeight + rowGap),
    }),
  );
  const automatic = layoutBounds(points, waypoints);
  if (autoLayout) return automatic;
  const saved = new Map(
    flow.nodes.flatMap(({ id, position }) => {
      const auto = points.get(id)!;
      return position && (position.x !== auto.x || position.y !== auto.y)
        ? [[id, position] as const]
        : [];
    }),
  );
  return overrideLayout(automatic, flow.edges, saved);
}

export function moveGraphPoint(
  layout: Layout,
  edges: GraphEdge[],
  { id, point }: { id: string; point: Point },
) {
  return overrideLayout(layout, edges, new Map([[id, point]]));
}
