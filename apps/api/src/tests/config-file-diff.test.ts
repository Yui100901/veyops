import assert from 'node:assert/strict';
import test from 'node:test';
import { configFileDiff } from '../modules/config-files/config-file-diff';

test('configuration diff aligns insertions and repeated lines with the original line numbers', () => {
  const old = 'port=80\nkeep\nkeep\nmode=off\n';
  const next = 'port=443\nkeep\nkeep\nmode=off\ntimeout=10\n';
  assert.deepEqual(configFileDiff(old, old), { lines: [], truncated: false });
  const diff = configFileDiff(old, next);
  assert.equal(diff.truncated, false);
  assert.deepEqual(
    diff.lines.filter((line) => line.kind !== 'context'),
    [
      { kind: 'remove', oldLine: 1, newLine: null, text: 'port=80' },
      { kind: 'add', oldLine: null, newLine: 1, text: 'port=443' },
      { kind: 'add', oldLine: null, newLine: 5, text: 'timeout=10' },
    ],
  );
  assert.deepEqual(
    configFileDiff('x', 'x\r\n').lines.map((l) => l.text),
    ['x 〔行末无换行〕', 'x␍'],
  );
  assert.equal(configFileDiff('', 'new\n').lines[0].newLine, 1);
  assert.equal(configFileDiff('old\n', '').lines[0].oldLine, 1);
});

test('configuration diff limits work and report size while showing both sides of a large rewrite', () => {
  const file = (prefix: string) =>
    Array.from({ length: 8_000 }, (_, i) => prefix + i + '\n').join('');
  const diff = configFileDiff(file('old'), file('new'));
  assert.equal(diff.truncated, true);
  assert.ok(diff.lines.length <= 80);
  assert.ok(diff.lines.some((line) => line.kind === 'remove'));
  assert.ok(diff.lines.some((line) => line.kind === 'add'));
  const prefix = file('keep');
  const tail = configFileDiff(prefix + 'old\n', prefix + 'new\n');
  assert.equal(tail.truncated, false);
  assert.equal(tail.lines.at(-1)?.newLine, 8001);
  const long = configFileDiff('', 'x'.repeat(70_000));
  assert.equal(long.truncated, true);
  assert.ok(long.lines[0].text.length <= 321);
});
