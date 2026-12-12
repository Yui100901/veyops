import {
  Injectable,
  Logger,
  type OnApplicationBootstrap,
  type OnModuleDestroy,
} from '@nestjs/common';
import { ServiceProtectionService } from './service-protection.service';

@Injectable()
export class ServiceProtectionScheduler implements OnApplicationBootstrap, OnModuleDestroy {
  private readonly logger = new Logger(ServiceProtectionScheduler.name);
  private timer?: NodeJS.Timeout;
  private running?: Promise<void>;
  private stopped = false;

  constructor(private readonly protection: ServiceProtectionService) {}

  onApplicationBootstrap() {
    if (process.env.WORKER_ENABLED !== 'false') this.start();
  }

  start() {
    if (
      this.timer ||
      this.stopped ||
      process.env.GO_CONTROL_MODULES?.split(',').some(
        (m) => m.trim() === 'service-protection-scheduler',
      )
    )
      return;
    const poll = () => {
      if (this.running) return;
      this.running = this.protection
        .scheduleDue()
        .then(() => undefined)
        .catch(() => this.logger.warn('业务数据库保护计划调度失败，下轮将重试'))
        .finally(() => {
          this.running = undefined;
        });
    };
    this.timer = setInterval(poll, 15_000);
    this.timer.unref();
    poll();
  }

  async onModuleDestroy() {
    this.stopped = true;
    clearInterval(this.timer);
    await this.running;
  }
}
