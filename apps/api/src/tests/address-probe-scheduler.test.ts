import 'reflect-metadata';
import assert from 'node:assert/strict';
import { test } from 'node:test';
import { AddressProbeScheduler } from '../modules/address-probes/address-probe-scheduler.service';
import { AddressProbesService } from '../modules/address-probes/address-probes.service';
import type { AddressProbeTransport } from '../modules/address-probes/address-probe-transport.service';
import { observation } from '../modules/address-probes/address-probe-http';
import type { ProbeJob, ProbeObservation } from '../modules/address-probes/address-probe.types';

function latch() {
  let resolve!: () => void;
  const promise = new Promise<void>((done) => {
    resolve = done;
  });
  return { promise, resolve };
}

test(
  'address sampling refills slots while a slow probe is in flight and checks authorization before I/O',
  { timeout: 5000 },
  async () => {
    const addresses = Array.from({ length: 8 }, (_, i) => String(i));
    const stored = new Map<string, ProbeObservation>();
    const release = latch();
    const others = latch();
    const checked: string[] = [];
    let active = 0,
      peak = 0;
    const store = {
      async claim(limit: number) {
        return addresses.splice(0, limit).map((addressId) => ({ addressId }) as ProbeJob);
      },
      async authorize({ addressId }: ProbeJob) {
        return addressId !== '2';
      },
      async complete({ addressId }: ProbeJob, reading: ProbeObservation) {
        stored.set(addressId, reading);
        if (stored.size === 7) others.resolve();
        return true;
      },
    };
    const transport = {
      async check({ addressId }: ProbeJob) {
        checked.push(addressId);
        peak = Math.max(peak, ++active);
        if (addressId === '0') await release.promise;
        --active;
        return observation('UP', 'OK', 3, 200);
      },
    };
    const scheduler = new AddressProbeScheduler(
      store as unknown as AddressProbesService,
      transport as unknown as AddressProbeTransport,
    );
    const first = scheduler.tick();
    try {
      assert.equal(scheduler.tick(), first);
      await others.promise;
      assert.equal(stored.has('0'), false);
      assert.equal(checked.includes('2'), false);
      assert.deepEqual(stored.get('2'), observation('UNKNOWN', 'LOCATION'));
    } finally {
      release.resolve();
      await first;
      await scheduler.onModuleDestroy();
    }
    assert.equal(stored.size, 8);
    assert.ok(peak <= 4);
  },
);
