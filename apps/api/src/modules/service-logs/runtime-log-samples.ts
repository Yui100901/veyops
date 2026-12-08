import { ServiceUnavailableException } from '@nestjs/common';
import { createHmac, randomBytes } from 'node:crypto';

export function sharePending<T>(
  pending: Map<string, Promise<T>>,
  key: string,
  read: () => Promise<T>,
) {
  const existing = pending.get(key);
  if (existing) return existing;
  if (pending.size >= 64) throw new ServiceUnavailableException('并发日志读取已满，请稍后重试');
  const next = read().finally(() => pending.delete(key));
  pending.set(key, next);
  return next;
}

interface Sample {
  lines: string[];
  cursor: string;
  observedAt: number;
}
const maxAge = 5000;
const maxCachedChars = 4 * 1024 * 1024;

export class RuntimeLogSamples {
  private readonly key = randomBytes(32);
  private readonly pending = new Map<string, Promise<Sample>>();
  private readonly recent = new Map<string, { sample: Sample; chars: number }>();
  private cachedChars = 0;
  private cleanup?: NodeJS.Timeout;

  digest(fields: unknown) {
    return createHmac('sha256', this.key).update(JSON.stringify(fields)).digest('hex');
  }

  async get(scope: string, cursor: string | undefined, read: () => Promise<string[]>) {
    const sample = await this.sample(scope, read);
    const unchanged = sample.cursor === cursor;
    return { ...sample, lines: unchanged ? [] : sample.lines, unchanged };
  }

  private async sample(scope: string, read: () => Promise<string[]>) {
    const cached = this.recent.get(scope)?.sample;
    if (cached && Date.now() - cached.observedAt < maxAge) return cached;
    return sharePending(this.pending, scope, async () => {
      const lines = await read();
      const sample = { lines, cursor: this.digest([scope, lines]), observedAt: Date.now() };
      // Bound retained redacted text independently of the caller's limit or line length.
      const chars = lines.reduce((size, line) => size + line.length, 0);
      this.evict(scope);
      if (chars <= maxCachedChars) {
        while (this.recent.size >= 64 || this.cachedChars + chars > maxCachedChars)
          this.evict(this.recent.keys().next().value!);
        this.recent.set(scope, { sample, chars });
        this.cachedChars += chars;
        this.scheduleExpiry();
      }
      return sample;
    });
  }
  private evict(scope: string) {
    const entry = this.recent.get(scope);
    if (!entry) return;
    this.cachedChars -= entry.chars;
    this.recent.delete(scope);
  }

  private scheduleExpiry() {
    if (this.cleanup) return;
    this.cleanup = setTimeout(() => {
      this.cleanup = undefined;
      for (const [scope, { sample }] of this.recent) {
        if (Date.now() - sample.observedAt >= maxAge) this.evict(scope);
      }
      if (this.recent.size) this.scheduleExpiry();
    }, maxAge).unref();
  }
}
