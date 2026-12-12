import {
  Injectable,
  Logger,
  type OnApplicationBootstrap,
  type OnModuleDestroy,
} from '@nestjs/common';
import { AddressProbesService } from './address-probes.service';
import { AddressProbeTransport } from './address-probe-transport.service';
import { observation } from './address-probe-http';
import type { ProbeJob } from './address-probe.types';

@Injectable()
export class AddressProbeScheduler implements OnApplicationBootstrap, OnModuleDestroy {
  private readonly logger = new Logger(AddressProbeScheduler.name);
  private readonly stop = new AbortController();
  private timer?: NodeJS.Timeout;
  private run?: Promise<void>;

  constructor(
    private readonly store: AddressProbesService,
    private readonly transport: AddressProbeTransport,
  ) {}

  onApplicationBootstrap() {
    if (process.env.WORKER_ENABLED !== 'false') this.start();
  }

  start() {
    if (
      this.timer ||
      this.stop.signal.aborted ||
      process.env.GO_CONTROL_MODULES?.split(',').some((m) => m.trim() === 'address-sampling')
    )
      return;
    this.timer = setInterval(() => {
      if (!this.run) void this.tick().catch(() => this.logger.warn('地址探测调度失败，下轮将重试'));
    }, 5000);
    this.timer.unref();
  }

  tick() {
    this.run ??= this.drain().finally(() => {
      this.run = undefined;
    });
    return this.run;
  }

  private async drain() {
    const active = new Set<Promise<void>>();
    let failed = false;
    try {
      while (!this.stop.signal.aborted && !failed) {
        const jobs = await this.store.claim(4 - active.size);
        for (const job of jobs) {
          const reading = this.collect(job)
            .catch(() => {
              failed = true;
            })
            .finally(() => active.delete(reading));
          active.add(reading);
        }
        if (!active.size) break;
        await Promise.race(active);
      }
    } finally {
      await Promise.allSettled(active);
    }
    if (failed) throw new Error('地址探测结果未能保存');
  }

  private async collect(job: ProbeJob) {
    if (this.stop.signal.aborted) return;
    const allowed = await this.store.authorize(job);
    const reading = allowed
      ? await this.transport.check(job, this.stop.signal)
      : observation('UNKNOWN', 'LOCATION');
    if (!this.stop.signal.aborted) await this.store.complete(job, reading);
  }

  async onModuleDestroy() {
    clearInterval(this.timer);
    this.stop.abort();
    await this.run?.catch(() => undefined);
  }
}
