const assert = require('node:assert/strict');
const ts = require('typescript');
const { join, normalize } = require('node:path');
const fs = require('node:fs');
const location = join(__dirname, 'generated-agent-check.ts');
const fixture = JSON.parse(
  fs.readFileSync(join(__dirname, '../../api/openapi/agent-v1.fixture.json')),
);
const types = { invoke: 'AgentInvoke', cancel: 'AgentCancel', event: 'AgentEvent' };
const sample = Object.entries(types)
  .map(
    ([key, type]) =>
      JSON.stringify(fixture[key]) + " satisfies components['schemas']['" + type + "'];",
  )
  .join('\n');
const host = ts.createCompilerHost({});
const read = host.readFile.bind(host);
host.readFile = (file) =>
  normalize(file) === location
    ? "import type { components } from '../../apps/web/src/generated/wave1';\n" +
      sample.replace(/^(\{.*?\}) satisfies/gm, '($1) satisfies')
    : read(file);
const program = ts.createProgram(
  [location],
  {
    noEmit: true,
    strict: true,
    skipLibCheck: true,
    types: [],
    target: ts.ScriptTarget.ES2022,
    moduleResolution: ts.ModuleResolutionKind.Node10,
  },
  host,
);
assert.deepEqual(
  ts
    .getPreEmitDiagnostics(program)
    .map((d) => ts.flattenDiagnosticMessageText(d.messageText, '\n')),
  [],
);
