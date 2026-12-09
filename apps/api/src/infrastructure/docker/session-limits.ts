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

  async run<T>(host: string, signal: AbortSignal, work: () => Promise<T>): Promise<T> {
    signal.throwIfAborted();
    await new Promise<void>((resolve, reject) => {
      const cancel = () => {
        this.pending.delete(enter);
        reject(signal.reason);
      };
      const enter = () => {
        const count = this.hosts.get(host) ?? 0;
        if (this.active >= this.total || count >= this.perHost) return;
        this.pending.delete(enter);
        signal.removeEventListener('abort', cancel);
        this.hosts.set(host, count + 1);
        this.active++;
        resolve();
      };
      this.pending.add(enter);
      signal.addEventListener('abort', cancel, { once: true });
      enter();
    });
    try {
      signal.throwIfAborted();
      return await work();
    } finally {
      this.active--;
      const remaining = this.hosts.get(host)! - 1;
      if (remaining) this.hosts.set(host, remaining);
      else this.hosts.delete(host);
      for (const enter of this.pending) {
        if (this.active >= this.total) break;
        enter();
      }
    }
  }
}
