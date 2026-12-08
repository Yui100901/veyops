import assert from 'node:assert/strict';
import { test } from 'node:test';
import {
  ServiceSampleQueue,
  type SampleTarget,
} from '../modules/service-logs/service-sample-queue';

function signal() {
  let resolve!: () => void;
  const done = new Promise<void>((ok) => {
    resolve = ok;
  });
  return { done, resolve };
}

test('a second tick while a due query is pending does not discard its work', async () => {
  const target = { id: 'location-a', serverId: 'host-a' };
  const queryEntered = signal(),
    release = signal();
  let queries = 0;
  const sampled: string[] = [];
  const queue = new ServiceSampleQueue(
    1,
    async () => {
      if (queries++) return [];
      queryEntered.resolve();
      await release.done;
      return [target];
    },
    async (row) => {
      sampled.push(row.id);
    },
  );
  const first = queue.tick();
  await queryEntered.done;
  const next = queue.tick();
  release.resolve();
  await Promise.all([first, next]);
  assert.deepEqual(sampled, [target.id]);
  await queue.close();
});

test('manual requests arriving during due discovery share one sample and its result', async () => {
  const target: SampleTarget = { id: 'location-a', serverId: 'host-a' };
  const queryEntered = signal(),
    release = signal(),
    sampleEntered = signal(),
    finish = signal();
  let discovered = false;
  const sampled: boolean[] = [];
  const queue = new ServiceSampleQueue(
    1,
    async () => {
      if (discovered) return [];
      discovered = true;
      queryEntered.resolve();
      await release.done;
      return [target];
    },
    async (_row, manual) => {
      sampled.push(manual);
      sampleEntered.resolve();
      await finish.done;
    },
  );
  const tick = queue.tick();
  await queryEntered.done;
  const manual = queue.refresh([target]);
  release.resolve();
  await sampleEntered.done;
  const joined = queue.refresh([target]);
  finish.resolve();
  await Promise.all([tick, manual, joined]);
  assert.deepEqual(sampled, [true]);
  await queue.close();
});

test('periodic scheduling observes a continuously busy drain only once', async () => {
  const started = signal(),
    release = signal();
  const problem = new Error('temporary database failure');
  let submitted = false;
  const reports: unknown[] = [];
  const queue = new ServiceSampleQueue(
    1,
    async () => {
      if (submitted) return [];
      submitted = true;
      return [{ id: 'a', serverId: 'host-a' }];
    },
    async () => {
      started.resolve();
      await release.done;
      throw problem;
    },
  );
  const onError = (error: unknown) => {
    reports.push(error);
  };
  queue.schedule(onError);
  await started.done;
  for (let index = 0; index < 50; index++) queue.schedule(onError);
  const drain = queue.tick();
  release.resolve();
  await assert.rejects(drain, problem);
  assert.deepEqual(reports, [problem]);
  await queue.close();
});
