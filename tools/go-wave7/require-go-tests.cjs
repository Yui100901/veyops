// Consume go test -json. A passing package can still have no matching test.
const { createInterface } = require('node:readline');
async function main() {
  const required = new Set(process.argv.slice(2));
  if (!required.size) throw new Error('Specify the required live tests');
  const passed = new Set(),
    skipped = new Set();
  let packagePassed = false,
    failed = false;
  for await (const line of createInterface({ input: process.stdin })) {
    const row = JSON.parse(line);
    if (row.Action === 'output' || row.Action === 'build-output') process.stdout.write(row.Output);
    if (row.Action === 'fail') failed = true;
    if (row.Action === 'skip' && row.Test) skipped.add(row.Test);
    if (row.Action === 'pass') {
      if (row.Test) passed.add(row.Test);
      else packagePassed = true;
    }
  }
  const missing = [...required].filter(
    (name) => !passed.has(name) || [...skipped].some((s) => s === name || s.startsWith(name + '/')),
  );
  console.log('Skipped:', [...skipped].join(', ') || '0');
  if (!packagePassed || failed || missing.length)
    throw new Error('Incomplete required run: ' + missing.join(', '));
}
main().catch((e) => {
  console.error(e.message);
  process.exitCode = 1;
});
