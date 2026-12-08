import { ServiceUnavailableException } from '@nestjs/common';

export type SampleTarget = { id: string; serverId: string };

type ManualRequest = {
  target: SampleTarget;
  resolve: () => void;
  reject: (reason: unknown) => void;
  done: Promise<void>;
};

/** Bounds one sampler's SSH work in this process. The row lease still arbitrates across workers. */
export class ServiceSampleQueue {
  private readonly active = new Map<string, Promise<void>>();
  private readonly hosts = new Set<string>();
  private readonly manual = new Map<string, ManualRequest>();
  private background = 0;
  private cutoff?: number;
  private runner?: Promise<void>;
  private observed?: Promise<void>;
  private wake?: () => void;
  private generation = 0;
  private closed = false;

  constructor(
    private readonly backgroundLimit: number,
    private readonly due: (
      cutoff: number,
      busyHosts: readonly string[],
      limit: number,
    ) => Promise<SampleTarget[]>,
    private readonly sample: (target: SampleTarget, manual: boolean) => Promise<void>,
  ) {}

  tick() {
    if (this.closed) return Promise.resolve();
    this.cutoff = Date.now();
    return this.drive();
  }

  schedule(onError: (error: unknown) => void) {
    const runner = this.tick();
    // Under sustained load many timer ticks can belong to the same drain.
    if (this.observed !== runner) {
      this.observed = runner;
      void runner.catch(onError);
    }
  }

  refresh(targets: SampleTarget[]) {
    if (this.closed) return Promise.reject(new ServiceUnavailableException('采集器正在停止'));
    const waiting = targets.map((target) => {
      const existing = this.active.get(target.id) ?? this.manual.get(target.id)?.done;
      if (existing) return existing;
      let resolve!: () => void, reject!: (reason: unknown) => void;
      const done = new Promise<void>((yes, no) => {
        resolve = yes;
        reject = no;
      });
      this.manual.set(target.id, { target, done, resolve, reject });
      return done;
    });
    // A standalone API can serve a manual refresh without polling the background queue.
    this.drive();
    return Promise.all(waiting).then(() => undefined);
  }

  async close() {
    this.closed = true;
    this.signal();
    for (const request of this.manual.values())
      request.reject(new ServiceUnavailableException('采集器正在停止'));
    this.manual.clear();
    await Promise.allSettled([this.runner, ...this.active.values()]);
  }

  private signal() {
    this.generation++;
    this.wake?.();
  }

  private drive() {
    this.signal();
    if (!this.runner) {
      this.runner = Promise.resolve().then(() => this.drain());
      // A manual refresh awaits its own work, not the lifetime of the background drain.
      void this.runner.catch(() => undefined);
    }
    return this.runner;
  }

  private launch(
    target: SampleTarget,
    request?: ManualRequest,
    onFailure?: (error: unknown) => void,
  ) {
    if (request) this.manual.delete(target.id);
    else this.background++;
    this.hosts.add(target.serverId);
    const task = this.sample(target, Boolean(request));
    this.active.set(target.id, task);
    const finish = () => {
      if (!request) this.background--;
      this.active.delete(target.id);
      this.hosts.delete(target.serverId);
      this.signal();
    };
    void task.then(
      () => {
        request?.resolve();
        finish();
      },
      (error: unknown) => {
        request?.reject(error);
        onFailure?.(error);
        finish();
      },
    );
  }

  private async drain() {
    let failure: unknown;
    const stopBackground = (error: unknown) => {
      // A failed DB read/write must not cause hot retries of a still-due row.
      failure = error;
      this.cutoff = undefined;
    };
    try {
      while (!this.closed) {
        const generation = this.generation;
        // Reserve one slot for an operator even when all background slots are occupied.
        for (const request of this.manual.values()) {
          const reserve = this.cutoff !== undefined && !this.background ? 1 : 0;
          if (this.active.size >= this.backgroundLimit + 1 - reserve) break;
          if (!this.hosts.has(request.target.serverId)) this.launch(request.target, request);
        }
        const free = Math.min(
          this.backgroundLimit - this.background,
          this.backgroundLimit + 1 - this.active.size,
        );
        if (this.cutoff !== undefined && free > 0) {
          const ready = await this.due(this.cutoff, [...this.hosts], free).catch(
            (error: unknown) => {
              stopBackground(error);
              return [];
            },
          );
          if (this.closed) break;
          let started = false;
          for (const target of ready) {
            if (this.cutoff === undefined) break;
            if (this.hosts.has(target.serverId) || this.active.has(target.id)) continue;
            started = true;
            const request = this.manual.get(target.id);
            this.launch(target, request, stopBackground);
          }
          if (started) continue;
        }
        if (generation !== this.generation) continue;
        if (!this.active.size) break;
        await new Promise<void>((resolve) => {
          this.wake = resolve;
        });
        this.wake = undefined;
      }
      if (failure) throw failure;
    } finally {
      this.cutoff = undefined;
      this.runner = undefined;
    }
  }
}
