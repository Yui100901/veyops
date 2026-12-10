// Regenerate with --write after changing the initial project canvas in TypeScript.
const assert = require('node:assert/strict');
const crypto = require('node:crypto');
const fs = require('node:fs');
const path = require('node:path');
const file = path.resolve(__dirname, '../../internal/control/minimal_project.json');
const ids = [];
const original = crypto.randomUUID;
crypto.randomUUID = () => {
  const id = original();
  ids.push(id);
  return id;
};
try {
  const {
    expandGraphTemplate,
  } = require('../../apps/api/dist/modules/execution-graphs/graph-flow-templates');
  const {
    compileCanvas,
  } = require('../../apps/api/dist/modules/execution-graphs/execution-graph-canvas');
  const graph = compileCanvas(
    expandGraphTemplate('MINIMAL_CI_CD', undefined, 'FLOW_V2').canvas,
    false,
  );
  let template = JSON.stringify(graph, null, 2) + '\n';
  ids.forEach((id, index) => {
    // Compiled node reference names contain a shortened form of the same UUID.
    for (let length = id.length; length >= 8; length--)
      template = template.replaceAll(id.slice(0, length), '@uuid' + index + ':' + length + '@');
  });
  if (process.argv.includes('--write')) fs.writeFileSync(file, template);
  else
    assert.equal(
      template,
      fs.readFileSync(file, 'utf8'),
      'Go default project graph differs from the template editor',
    );
} finally {
  crypto.randomUUID = original;
}

const probeFile = path.resolve(__dirname, '../../internal/control/server_probe.sh');
const { serverProbeCommand } = require('../../apps/api/dist/infrastructure/ssh/server-probe');
assert.equal(
  fs.readFileSync(probeFile, 'utf8'),
  serverProbeCommand + '\n',
  'Server probe commands differ',
);
