const graph = (nodes, edges, ends = [['start', 'end']]) => ({
  canvas: {
    model: 'FLOW_V2',
    templates: [],
    nodes: nodes.map(([id, type, name, config = {}], i) => ({
      id,
      type,
      name,
      position: { x: 40 + i * 218, y: 40 },
      ...config,
    })),
    edges: edges.map(([from, to, when]) => ({ from, to, when })),
    endpoints: ends.map(([startId, endId]) => ({ startId, endId })),
  },
  flows: [],
});
async function publish({ get, call, post }, base, definition) {
  const current = await get(base);
  const saved = await call('PUT', base + '/draft', {
    definition,
    expectedRevision: current.revision,
  });
  const { issues } = await post(base + '/validate', { definition });
  if (issues.length) throw new Error(JSON.stringify(issues));
  return post(base + '/publish', { expectedRevision: saved.revision });
}
module.exports = { graph, publish };
