import assert from 'node:assert/strict';
import test from 'node:test';
import { batchOutcome } from '../../apps/web/src/pages/operations/batch-outcome.ts';

test('batch summary distinguishes a connection timeout from a potentially dispatched command', () => {
  const timeout = { status: 'TIMED_OUT', startedAt: 100, exitCode: null };
  assert.equal(batchOutcome({ ...timeout, sshFailure: 'CONNECTION' }).result, 'FAILED');
  assert.equal(batchOutcome({ ...timeout, sshFailure: 'DISPATCHED' }).result, 'UNKNOWN');
  assert.equal(batchOutcome(timeout).result, 'UNKNOWN');
});

test('only interrupted targets with a recorded empty start time count as never started', () => {
  const interrupted = { status: 'NEEDS_ATTENTION', exitCode: null };
  assert.equal(batchOutcome({ ...interrupted, startedAt: null }).result, 'NOT_STARTED');
  assert.equal(batchOutcome({ ...interrupted, startedAt: 100 }).result, 'UNKNOWN');
  assert.equal(batchOutcome(interrupted).result, 'UNKNOWN');
  assert.equal(batchOutcome({ status: 'CANCELLED', startedAt: null }).result, 'NOT_STARTED');
  assert.equal(batchOutcome({ status: 'CANCELLED', startedAt: 100 }).result, 'UNKNOWN');
});
