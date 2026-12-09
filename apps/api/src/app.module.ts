import {FleetModule} from './modules/docker-fleet/fleet.module';
import { AppTransfersModule } from './modules/app-transfers/transfers.module';
import { ContainerRecreationsModule } from './modules/container-recreations/recreations.module';
import { ServiceProtectionModule } from './modules/service-protection/service-protection.module';
import { Module } from '@nestjs/common';
import { APP_GUARD } from '@nestjs/core';
import { DatabaseModule } from './core/database/database.service';
import { ExecutionGraphsModule } from './modules/execution-graphs/execution-graphs.module';
import { AuditModule } from './modules/audit/audit.service';
import { AuthModule } from './modules/auth/auth.module';
import { AuthGuard } from './modules/auth/auth.guard';
import { CredentialsModule } from './modules/credentials/credentials.service';
import { ServersModule } from './modules/servers/servers.service';
import { ConfigFilesModule } from './modules/config-files/config-files.module';
import { ConfigurationInspectionsModule } from './modules/servers/configuration-inspections.module';
import { ServerGroupsModule } from './modules/servers/server-groups';
import { ProjectsModule } from './modules/projects/projects.service';
import { EnvironmentSetsModule } from './modules/projects/environment-sets.service';
import { SshModule } from './infrastructure/ssh/ssh.module';
import { TasksModule } from './modules/tasks/tasks.module';
import { CommandCenterModule } from './modules/command-center/command-center.module';
import { OperationPlansModule } from './modules/operation-plans/operation-plans.module';
import { SystemModule } from './modules/system/system.controller';
import { BackupModule } from './modules/system/backup.controller';
import { ArtifactRetentionModule } from './modules/artifacts/artifact-retention.module';
import { BuildRunnerModule } from './infrastructure/build-runner/process-runner.service';
import { DeploymentTargetsModule } from './modules/deployment-targets/deployment-targets.service';
import { ServiceConfigsModule } from './modules/service-configs/service-configs.service';
import { ComposeTemplatesModule } from './modules/service-configs/compose-templates.service';
import { PipelinesModule } from './modules/pipelines/pipelines.module';
import { AiModule } from './modules/ai/ai.module';
import { InitialConfigurationModule } from './core/initial-configuration';
import { AddressProbesModule } from './modules/address-probes/address-probes.module';
import { PortalModule } from './modules/portal/portal.module';
import { ResourceSearchModule } from './modules/search/resource-search.module';
import { ImagesModule } from './modules/images/images.module';
import { ExternalJobsModule } from './modules/external-jobs/external-jobs.module';
import { OperationSchedulesModule } from './modules/operation-schedules/operation-schedules.module';
import { NotificationsModule } from './modules/notifications/notifications.module';
import { MountAttributionModule } from './modules/monitoring/mount-attribution.service';
import { MonitoringModule } from './modules/monitoring/monitoring.module';
import { VersionChecksModule } from './modules/deployments/version-checks.service';
import { SourceReviewModule } from './modules/deployments/source-review.service';
import { ServiceLogsModule } from './modules/service-logs/service-logs.module';
import { MaintenanceWindowsModule } from './modules/service-logs/maintenance-windows';
import { ServiceMonitorObservationsModule } from './modules/service-logs/service-monitor-observations.module';

import { GitSourcesModule } from './modules/git-sources/git-sources.service';

@Module({
  imports: [
    DatabaseModule,
    AuditModule,
    AuthModule,
    CredentialsModule,
    GitSourcesModule,
    SshModule,
    ServersModule,
    ServerGroupsModule,
    ConfigurationInspectionsModule,
    ConfigFilesModule,
    ProjectsModule,
    EnvironmentSetsModule,
    PortalModule,
    AddressProbesModule,
    ResourceSearchModule,
    ImagesModule,
    DeploymentTargetsModule,
    ServiceConfigsModule,
    ComposeTemplatesModule,
    BuildRunnerModule,
    TasksModule,
    CommandCenterModule,
    OperationPlansModule,
    PipelinesModule,
    ExecutionGraphsModule,
    AiModule,
    InitialConfigurationModule,
    SystemModule,
    BackupModule,
    ServiceProtectionModule,
    ArtifactRetentionModule,
    OperationSchedulesModule,
    ExternalJobsModule,
    NotificationsModule,
    MonitoringModule,
    MountAttributionModule,
    SourceReviewModule,
    VersionChecksModule,
    ServiceLogsModule,
    ContainerRecreationsModule,
    AppTransfersModule,
    FleetModule,
    ServiceMonitorObservationsModule,
    MaintenanceWindowsModule,
  ],
  providers: [{ provide: APP_GUARD, useClass: AuthGuard }],
})
export class AppModule {}
