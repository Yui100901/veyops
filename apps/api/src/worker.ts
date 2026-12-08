import 'reflect-metadata';
import './core/config';
import { NestFactory } from '@nestjs/core';
import { AppModule } from './app.module';
import { ServiceProtectionScheduler } from './modules/service-protection/service-protection-scheduler';
import { TaskWorkerService } from './modules/tasks/task-worker.service';
import { NotificationsService } from './modules/notifications/notifications.service';
import { MonitoringService } from './modules/monitoring/monitoring.service';
import { ServiceLogsService } from './modules/service-logs/service-logs.service';
import { ServiceMonitorObservations } from './modules/service-logs/service-monitor-observations.service';
import { ServiceRuntimeDiscovery } from './modules/service-logs/service-runtime-discovery.service';

async function main() {
  const app = await NestFactory.createApplicationContext(AppModule, { abortOnError: false });
  app.enableShutdownHooks();
  app.get(TaskWorkerService).start(true);
  app.get(ServiceProtectionScheduler).start();
  app.get(NotificationsService).start();
  app.get(MonitoringService).start();
  app.get(ServiceLogsService).start();
  app.get(ServiceMonitorObservations).start();
  app.get(ServiceRuntimeDiscovery).start();
  console.log('veyops Worker ready');
}

void main().catch((error: unknown) => {
  console.error(
    `Worker startup failed: ${error instanceof Error ? error.name : 'UnknownError'}. Check configuration and migrations.`,
  );
  process.exitCode = 1;
});
