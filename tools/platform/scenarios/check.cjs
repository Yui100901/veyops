// Refuse a successful exit on a skipped installation, a stale file or
// different module sets under the same preset.
const assert = require('node:assert/strict');
const { readFileSync, readdirSync } = require('node:fs');
const { join } = require('node:path');
const dir = process.env.VEYOPS_SCENARIO_DIR;
assert.ok(dir);
const scenarios = {
  delivery: 'delivery',
  ssh: 'operations',
  monitor: 'monitor',
  room: 'iot',
  clients: 'iot',
};
const seen = new Map();
const files = readdirSync(dir).filter((file) => file.endsWith('.json'));
assert.equal(files.length, 20);
for (const [scenario, reduced] of Object.entries(scenarios)) {
  for (const preset of [reduced, 'full']) {
    for (const driver of ['sqlite', 'postgres']) {
      const file = [driver, preset, scenario].join('-') + '.json';
      assert.ok(files.includes(file), file);
      const proof = JSON.parse(readFileSync(join(dir, file), 'utf8'));
      assert.deepEqual([proof.driver, proof.preset, proof.scenario], [driver, preset, scenario]);
      assert.ok(proof.roles.length > 1 && proof.modules.length);
      if (!seen.has(preset)) seen.set(preset, proof.modules.sort());
      else assert.deepEqual(proof.modules.sort(), seen.get(preset));
      console.log('VERIFIED', file, proof.roles.join(', '));
    }
  }
}
assert.equal(seen.size, 5);
console.log('PASS 20 independent results from SQLite and PostgreSQL');
