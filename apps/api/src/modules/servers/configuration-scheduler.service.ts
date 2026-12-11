import {
  Injectable,
  Logger,
  type OnApplicationBootstrap,
  type OnModuleDestroy,
} from '@nestjs/common';
import { ConfigurationCollectorService } from './configuration-collector.service';
import { ConfigurationInspectionsService } from './configuration-inspections.service';

@Injectable()
export class ConfigurationSchedulerService implements OnApplicationBootstrap, OnModuleDestroy {
  private readonly logger = new Logger(ConfigurationSchedulerService.name);
  private timer?: NodeJS.Timeout;
  private running?: Promise<void>;
  private stopped = false;

  constructor(
    private readonly inspections: ConfigurationInspectionsService,
    private readonly collector: ConfigurationCollectorService,
  ) {}

  onApplicationBootstrap() {
    if (process.env.WORKER_ENABLED !== 'false') this.start();
  }

  start() {
    if (
      this.timer ||
      this.stopped ||
      process.env.GO_CONTROL_MODULES?.split(',').some((m) => m.trim() === 'inspection-history')
    )
      return;
    this.timer = setInterval(() => {
      if (!this.running)
        void this.tick().catch(() => this.logger.warn('配置盘点调度失败，将在下一轮重试'));
    }, 15_000);
    this.timer.unref();
  }

  tick(now = Date.now()) {
    if (this.stopped) return Promise.resolve();
    this.running ??= this.inspections.runDue(this.collector.cycle(), now).finally(() => {
      this.running = undefined;
    });
    return this.running;
  }

  async onModuleDestroy() {
    this.stopped = true;
    clearInterval(this.timer);
    this.collector.stopSampling();
    await this.running?.catch(() => undefined);
  }
}
