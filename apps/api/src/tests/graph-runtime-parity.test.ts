import 'reflect-metadata';
import test from 'node:test';
import assert from 'node:assert/strict';
import { compileCanvas } from '../modules/execution-graphs/execution-graph-canvas';
import { flowSelection } from '../modules/execution-graphs/graph-run-lifecycle';
import { withGraphRuntime, runtimeSelection } from '../modules/execution-graphs/graph-runtime';

test(
  'Go and TS route the selected build or deploy entry only to its paired end',
  { skip: !process.env.VEYOPS_GRAPH_GO_BINARY },
  async () => {
    const { flows } = compileCanvas(
      {
        model: 'FLOW_V2',
        templates: [],
        nodes: [
          { id: 'build', type: 'START', name: 'Build' },
          { id: 'deploy', type: 'START', name: 'Deploy' },
          { id: 'compile', type: 'LOG', name: 'Compile', message: 'Build' },
          { id: 'verify', type: 'LOG', name: 'Verify', message: 'Check' },
          { id: 'publish', type: 'LOG', name: 'Publish', message: 'Publish' },
          { id: 'built', type: 'END', name: 'Built' },
          { id: 'deployed', type: 'END', name: 'Deployed' },
        ],
        edges: [
          { from: 'build', to: 'compile' },
          { from: 'build', to: 'verify' },
          { from: 'verify', to: 'built' },
          { from: 'compile', to: 'built' },
          { from: 'deploy', to: 'publish' },
          { from: 'publish', to: 'deployed' },
        ],
        endpoints: [
          { startId: 'build', endId: 'built' },
          { startId: 'deploy', endId: 'deployed' },
        ],
      },
      true,
    );
    await withGraphRuntime(async (native) => {
      assert.ok(native);
      for (const flow of flows) {
        const selected = await runtimeSelection(native, flow, {});
        assert.deepEqual(selected, flowSelection(flow, {}));
        assert.equal(selected.ordered.at(-1)?.id, flow.id === 'build' ? 'built' : 'deployed');
      }
    });
  },
);
