import { Injectable, ServiceUnavailableException, type OnModuleDestroy } from '@nestjs/common';
import { SshService, type SshTarget } from '../../infrastructure/ssh/ssh.service';
import { DatabaseService } from '../../core/database/database.service';
import {
  configurationIdentity,
  sampleAllowed,
  unavailableSample,
  sampleWithBudget,
} from './configuration-probe-budget';
import { sampleConfiguration, type ConfigurationSample } from './configuration-comparison';

export type { ConfigurationSample } from './configuration-comparison';
export type ConfigurationCycle = Map<string, Promise<ConfigurationSample>>;

type Pending = {
  target: SshTarget;
  key: string;
  requestedAt: number;
  identity: string;
  automatic: boolean;
  resolve: (sample: ConfigurationSample) => void;
  reject: (error: unknown) => void;
};

function concurrencyBudget() {
  const limit = Number(process.env.CONFIGURATION_SAMPLE_CONCURRENCY ?? 4);
  if (!Number.isInteger(limit) || limit < 1 || limit > 16)
    throw new Error('CONFIGURATION_SAMPLE_CONCURRENCY 必须是 1–16 的整数');
  return limit;
}

@Injectable()
export class ConfigurationCollectorService implements OnModuleDestroy {
  private readonly limit = concurrencyBudget();
  private readonly stop = new AbortController();
  private readonly activeHosts = new Set<string>();
  private readonly pending: Pending[] = [];
  private readonly requests = new Map<string, Promise<ConfigurationSample>>();

  constructor(
    private readonly ssh: SshService,
    private readonly database: DatabaseService,
  ) {}

  cycle(): ConfigurationCycle {
    return new Map();
  }

  get shuttingDown() {
    return this.stop.signal.aborted;
  }

  stopSampling() {
    this.stop.abort();
    for (const request of this.pending.splice(0)) {
      this.requests.delete(request.key);
      request.reject(new ServiceUnavailableException('服务器配置采集器正在停止'));
    }
  }

  async collect(targets: SshTarget[], cycle = this.cycle(), options: { automatic?: boolean } = {}) {
    if (this.stop.signal.aborted) throw new ServiceUnavailableException('服务器配置采集器正在停止');
    const unique = new Map(targets.map((target) => [target.id, target]));
    return Promise.all(
      [...unique.values()].map((target) => this.request(target, cycle, options.automatic === true)),
    );
  }

  private async request(target: SshTarget, cycle: ConfigurationCycle, automatic: boolean) {
    const identity = configurationIdentity(target);
    const key = (automatic ? 'automatic:' : 'manual:') + identity;
    let result = cycle.get(key) ?? this.requests.get(key);
    if (result && !(await sampleAllowed(this.database.db, target, automatic)))
      return unavailableSample(target);
    if (!result) {
      if (this.pending.length >= 1000)
        throw new ServiceUnavailableException('服务器配置采集队列已满，请稍后重试');
      result = new Promise<ConfigurationSample>((resolve, reject) => {
        this.pending.push({
          key,
          identity,
          target,
          automatic,
          requestedAt: Date.now(),
          resolve,
          reject,
        });
      });
      this.requests.set(key, result);
      this.drain();
    }
    cycle.set(key, result);
    return result.then((sample) => ({ ...sample, serverName: target.name }));
  }

  private drain() {
    while (!this.stop.signal.aborted && this.activeHosts.size < this.limit) {
      const index = this.pending.findIndex(({ target }) => !this.activeHosts.has(target.id));
      if (index < 0) return;
      const [request] = this.pending.splice(index, 1);
      this.activeHosts.add(request.target.id);
      void this.run(request);
    }
  }

  private async run(request: Pending) {
    try {
      const sample = await sampleWithBudget(
        this.database.db,
        request.target,
        request.identity,
        request.automatic,
        this.limit,
        request.requestedAt,
        this.stop.signal,
        (signal) => sampleConfiguration(this.ssh, request.target, signal),
      );
      if (this.stop.signal.aborted)
        throw new ServiceUnavailableException('服务器配置采集器正在停止');
      request.resolve(sample);
    } catch (error) {
      request.reject(error);
    } finally {
      this.requests.delete(request.key);
      this.activeHosts.delete(request.target.id);
      this.drain();
    }
  }

  async onModuleDestroy() {
    this.stopSampling();
    const active = [...this.requests.values()];
    await Promise.allSettled(active);
  }
}
