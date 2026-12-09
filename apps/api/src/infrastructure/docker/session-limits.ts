// The SSH service is scoped to an API/worker process. Keep noisy dashboards on one
// host from consuming every connection while allowing unrelated hosts to proceed.
export class DockerSessionLimits {
  private active = 0;
  private readonly hosts = new Map<string, number>();
  private readonly pending = new Set<() => void>();

  constructor(
    private readonly total = 24,
    private readonly perHost = 4,
  ) {}

  async run<T>(
    host: string | readonly string[],
    signal: AbortSignal,
    work: () => Promise<T>,
  ): Promise<T> {
    const keys = [...new Set(typeof host === 'string' ? [host] : host)];
    signal.throwIfAborted();
    await new Promise<void>((resolve, reject) => {
      const cancel = () => {
        this.pending.delete(enter);
        reject(signal.reason);
      };
      const enter = () => {
        if (
          this.active >= this.total ||
          keys.some((key) => (this.hosts.get(key) ?? 0) >= this.perHost)
        )
          return;
        this.pending.delete(enter);
        signal.removeEventListener('abort', cancel);
        for (const key of keys) this.hosts.set(key, (this.hosts.get(key) ?? 0) + 1);
        this.active++;
        resolve();
      };
      this.pending.add(enter);
      signal.addEventListener('abort', cancel, { once: true });
      enter();
    });
    try {
      const keys = [...new Set(typeof host === 'string' ? [host] : host)];
      signal.throwIfAborted();
      return await work();
    } finally {
      this.active--;
      for (const key of keys) {
        const remaining = this.hosts.get(key)! - 1;
        if (remaining) this.hosts.set(key, remaining);
        else this.hosts.delete(key);
      }
      for (const enter of this.pending) {
        if (this.active >= this.total) break;
        enter();
      }
    }
  }
}
