type Point = { x: number; y: number };
type Rectangle = { left: number; top: number; right: number; bottom: number };
type Segment = readonly [Point, Point];
type Cubic = readonly [Point, Point, Point, Point];
type Link = { id: string; name: string; from: string; to: string };
type Axis = 'x' | 'y';
type Port = { tip: Point; outside: Point; axis: Axis; preference: number };
type Step = { point: Point; axis: Axis; cost: number; priority: number; previous?: Step };

const clearance = 7;
const laneGap = 10;
const bendCost = 18;
const crossingCost = 96;
export const triggerCanvasInset = clearance + laneGap + 6;

function rectangle(point: Point, width: number, height: number, padding: number): Rectangle {
  return {
    left: point.x - padding,
    top: point.y - padding,
    right: point.x + width + padding,
    bottom: point.y + height + padding,
  };
}

function positiveOverlap(a: number, b: number, c: number, d: number) {
  return Math.min(Math.max(a, b), Math.max(c, d)) - Math.max(Math.min(a, b), Math.min(c, d));
}

function ports(
  point: Point,
  slot: number,
  width: number,
  height: number,
  from: boolean,
  padding: number,
): Port[] {
  const x = Math.round(point.x + 16 + slot * (width - 32));
  // Keep side ports clear of the main graph's middle-height sockets.
  const y = Math.round(point.y + 10 + slot * (height / 2 - 19) + (from ? 0 : height / 2 + 4));
  const gap = from ? 0 : Math.min(4, padding);
  const port = (tip: Point, outside: Point, axis: Axis, preferred = false) => ({
    tip,
    outside,
    axis,
    preference: preferred ? 0 : 10,
  });
  return [
    port({ x: point.x - gap, y }, { x: point.x - padding, y }, 'x', !from),
    port({ x: point.x + width + gap, y }, { x: point.x + width + padding, y }, 'x', from),
    port({ x, y: point.y - gap }, { x, y: point.y - padding }, 'y'),
    port({ x, y: point.y + height + gap }, { x, y: point.y + height + padding }, 'y'),
  ];
}

function occupied([start, end]: Segment, box: Rectangle) {
  return start.y === end.y
    ? start.y > box.top &&
        start.y < box.bottom &&
        positiveOverlap(start.x, end.x, box.left, box.right) > 0
    : start.x > box.left &&
        start.x < box.right &&
        positiveOverlap(start.y, end.y, box.top, box.bottom) > 0;
}

function contains(box: Rectangle, point: Point) {
  return point.x > box.left && point.x < box.right && point.y > box.top && point.y < box.bottom;
}

function sample([a, b, c, d]: Cubic): Segment[] {
  if (a.y === b.y && b.y === c.y && c.y === d.y && a.x <= b.x && b.x <= c.x && c.x <= d.x)
    return [[a, d]];
  const points = Array.from({ length: 9 }, (_, i) => {
    const t = i / 8;
    const u = 1 - t;
    const value = (axis: Axis) =>
      u ** 3 * a[axis] + 3 * u ** 2 * t * b[axis] + 3 * u * t ** 2 * c[axis] + t ** 3 * d[axis];
    return { x: value('x'), y: value('y') };
  });
  return points.slice(1).map((point, i) => [points[i]!, point]);
}

function corridorTraffic(axis: Axis, fixed: number, solid: Segment[], dashed: Segment[]) {
  const across = axis === 'x' ? 'y' : 'x';
  const crossings: number[] = [];
  const parallels: { start: number; end: number; cost: number }[] = [];
  function record([a, b]: Segment, cost: number) {
    if (a[across] === b[across]) {
      if (Math.abs(fixed - a[across]) < laneGap)
        parallels.push({ start: a[axis], end: b[axis], cost });
      return;
    }
    if (fixed < Math.min(a[across], b[across]) || fixed > Math.max(a[across], b[across])) return;
    const fraction = (fixed - a[across]) / (b[across] - a[across]);
    if (fraction < 1) crossings.push(a[axis] + (b[axis] - a[axis]) * fraction);
  }
  solid.forEach((line) => record(line, 3));
  dashed.forEach((line) => record(line, 4));
  crossings.sort((a, b) => a - b);
  function before(value: number) {
    let lo = 0;
    let hi = crossings.length;
    while (lo < hi) {
      const mid = (lo + hi) >> 1;
      if (crossings[mid]! < value) lo = mid + 1;
      else hi = mid;
    }
    return lo;
  }
  return (start: number, end: number) =>
    (before(end) - before(start)) * crossingCost +
    parallels.reduce(
      (total, line) =>
        total + Math.max(0, positiveOverlap(start, end, line.start, line.end)) * line.cost,
      0,
    );
}

class Frontier {
  private readonly items: Step[] = [];

  add(step: Step) {
    let slot = this.items.length;
    this.items.push(step);
    while (slot > 0) {
      const parent = (slot - 1) >> 1;
      if (this.items[parent]!.priority <= step.priority) break;
      this.items[slot] = this.items[parent]!;
      slot = parent;
    }
    this.items[slot] = step;
  }

  take() {
    const first = this.items[0];
    const last = this.items.pop();
    if (!this.items.length || !last) return first;
    let slot = 0;
    for (let child = 1; child < this.items.length; child = slot * 2 + 1) {
      if (
        child + 1 < this.items.length &&
        this.items[child + 1]!.priority < this.items[child]!.priority
      )
        child++;
      if (last.priority <= this.items[child]!.priority) break;
      this.items[slot] = this.items[child]!;
      slot = child;
    }
    this.items[slot] = last;
    return first;
  }
}

const distance = (a: Point, b: Point) => Math.abs(a.x - b.x) + Math.abs(a.y - b.y);
const order = (values: number[]) => [...new Set(values)].sort((a, b) => a - b);

function route(
  sources: Port[],
  ends: Port[],
  boxes: Rectangle[],
  solid: Segment[],
  dashed: Segment[],
  frame: Rectangle,
) {
  if (!sources.length || !ends.length) return;
  const allPorts = [...sources, ...ends];
  const xs = order([
    frame.left,
    frame.right,
    ...boxes.flatMap(({ left, right }) => [left, right]),
    ...allPorts.map(({ outside }) => outside.x),
    ...dashed
      .flatMap(([a, b]) => (a.x === b.x ? [a.x - laneGap, a.x + laneGap] : []))
      .filter((x) => x > frame.left && x < frame.right),
  ]);
  const ys = order([
    frame.top,
    frame.bottom,
    ...boxes.flatMap(({ top, bottom }) => [top, bottom]),
    ...allPorts.map(({ outside }) => outside.y),
    ...dashed
      .flatMap(([a, b]) => (a.y === b.y ? [a.y - laneGap, a.y + laneGap] : []))
      .filter((y) => y > frame.top && y < frame.bottom),
  ]);
  const axisIndices = {
    x: new Map(xs.map((value, i) => [value, i])),
    y: new Map(ys.map((value, i) => [value, i])),
  };
  const coordinates = { x: xs, y: ys };
  const coordinateKey = ({ x, y }: Point) =>
    axisIndices.x.get(x)! + xs.length * axisIndices.y.get(y)!;
  const axisKey = (coord: number, axis: Axis) => coord * 2 + (axis === 'y' ? 1 : 0);
  const targets = new Map(ends.map((port) => [coordinateKey(port.outside), port]));
  const frontier = new Frontier();
  const costs = new Map<number, number>();
  const distances = new Map<number, number>();
  const segmentCosts = new Map<number, number>();
  const corridors = { x: new Map<number, Rectangle[]>(), y: new Map<number, Rectangle[]>() };
  const traffic = {
    x: new Map<number, ReturnType<typeof corridorTraffic>>(),
    y: new Map<number, ReturnType<typeof corridorTraffic>>(),
  };
  let result: { step: Step; port: Port; cost: number } | undefined;

  function enqueue(point: Point, axis: Axis, cost: number, previous?: Step) {
    const coord = coordinateKey(point);
    const key = axisKey(coord, axis);
    if (cost >= (costs.get(key) ?? Infinity)) return;
    costs.set(key, cost);
    const heuristic =
      distances.get(coord) ?? Math.min(...ends.map(({ tip }) => distance(point, tip)));
    distances.set(coord, heuristic);
    frontier.add({ point, axis, cost, priority: cost + heuristic * 1.15, previous });
  }

  function segmentCost(start: Point, end: Point, axis: Axis) {
    const a = start[axis] < end[axis] ? start : end;
    const b = a === start ? end : start;
    const key = axisKey(coordinateKey(a), axis);
    const cached = segmentCosts.get(key);
    if (cached !== undefined) return cached;
    const across = axis === 'x' ? 'y' : 'x';
    const fixed = start[across];
    const corridor =
      corridors[axis].get(fixed) ??
      boxes.filter((box) =>
        axis === 'x'
          ? fixed > box.top && fixed < box.bottom
          : fixed > box.left && fixed < box.right,
      );
    corridors[axis].set(fixed, corridor);
    const segment = [a, b] as const;
    let cost = Infinity;
    if (!corridor.some((box) => occupied(segment, box))) {
      const congestion = traffic[axis].get(fixed) ?? corridorTraffic(axis, fixed, solid, dashed);
      traffic[axis].set(fixed, congestion);
      cost = b[axis] - a[axis] + congestion(a[axis], b[axis]);
    }
    segmentCosts.set(key, cost);
    return cost;
  }

  sources.forEach(({ tip, outside, axis, preference }) =>
    enqueue(outside, axis, distance(tip, outside) + preference),
  );
  // Search just the channels between nodes, independent of the canvas dimensions in pixels.
  for (let visit = 0; visit < 18000; visit++) {
    const step = frontier.take();
    if (!step || (result && step.priority >= result.cost)) break;
    const coordinate = coordinateKey(step.point);
    if (step.cost !== costs.get(axisKey(coordinate, step.axis))) continue;
    const port = targets.get(coordinate);
    if (port) {
      const cost =
        step.cost +
        distance(step.point, port.tip) +
        port.preference +
        (port.axis === step.axis ? 0 : bendCost);
      if (!result || cost < result.cost) result = { step, port, cost };
    }
    for (const axis of ['x', 'y'] as const) {
      const index = axisIndices[axis].get(step.point[axis])!;
      for (const next of [coordinates[axis][index - 1], coordinates[axis][index + 1]]) {
        if (next === undefined) continue;
        const point = { ...step.point, [axis]: next };
        const cost = segmentCost(step.point, point, axis);
        if (Number.isFinite(cost))
          enqueue(point, axis, step.cost + cost + (axis === step.axis ? 0 : bendCost), step);
      }
    }
  }

  if (!result) return;
  const path = [result.port.tip];
  let step: Step | undefined = result.step;
  while (step) {
    path.push(step.point);
    if (!step.previous) path.push(sources.find(({ outside }) => outside === step!.point)!.tip);
    step = step.previous;
  }
  return path.reverse().filter((point, i, items) => {
    if (!i || i === items.length - 1) return true;
    const before = items[i - 1]!;
    const after = items[i + 1]!;
    return (
      (before.x !== point.x || point.x !== after.x) && (before.y !== point.y || point.y !== after.y)
    );
  });
}

export function routeTriggerLinks(
  nodes: ReadonlyMap<string, Point>,
  links: readonly Link[],
  solidEdges: readonly Cubic[],
  { width, height }: { width: number; height: number },
) {
  const visible = links
    .filter(({ from, to }) => nodes.has(from) && nodes.has(to) && from !== to)
    .sort((a, b) => a.id.localeCompare(b.id));
  if (!visible.length) return [];
  const positions = new Map<string, string[]>();
  for (const { id, from, to } of visible)
    for (const nodeId of [from, to]) {
      const slots = positions.get(nodeId) ?? [];
      slots.push(id);
      positions.set(nodeId, slots);
    }
  const boxesById = (padding: number) =>
    new Map([...nodes].map(([id, point]) => [id, rectangle(point, width, height, padding)]));
  const boxes = boxesById(clearance);
  const boundaries = [...boxes.values()];
  const frame = {
    left: Math.min(...boundaries.map(({ left }) => left)) - laneGap,
    top: Math.min(...boundaries.map(({ top }) => top)) - laneGap,
    right: Math.max(...boundaries.map(({ right }) => right)) + laneGap,
    bottom: Math.max(...boundaries.map(({ bottom }) => bottom)) + laneGap,
  };
  const solid = solidEdges.flatMap(sample);
  const dashed: Segment[] = [];
  let tightBoxes: Map<string, Rectangle> | undefined;
  return visible.map((link) => {
    function findPath(obstacles: Map<string, Rectangle>, padding: number, edges: Segment[]) {
      const getPorts = (id: string, from: boolean) => {
        const slots = positions.get(id)!;
        return ports(
          nodes.get(id)!,
          (slots.indexOf(link.id) + 1) / (slots.length + 1),
          width,
          height,
          from,
          padding,
        ).filter(({ tip, outside }) =>
          [...obstacles].every(
            ([nodeId, box]) =>
              nodeId === id || (!contains(box, outside) && !occupied([tip, outside], box)),
          ),
        );
      };
      return route(
        getPorts(link.from, true),
        getPorts(link.to, false),
        [...obstacles.values()],
        edges,
        dashed,
        frame,
      );
    }
    const path =
      findPath(boxes, clearance, solid) ?? findPath((tightBoxes ??= boxesById(2)), 2, []);
    if (path) path.slice(1).forEach((point, i) => dashed.push([path[i]!, point]));
    return { ...link, path };
  });
}
