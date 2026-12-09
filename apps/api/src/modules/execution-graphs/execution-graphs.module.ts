import { ImageRebuilds } from '../image-rebuilds/rebuilds.service';
import { RebuildOrigins } from '../image-rebuilds/rebuild-origin.service';
import { RebuildContext } from '../image-rebuilds/rebuild-context.service';
import { RebuildController } from '../image-rebuilds/rebuilds.controller';
import { Module } from '@nestjs/common';
import { PipelinesModule } from '../pipelines/pipelines.module';
import { ExecutionGraphsController } from './execution-graphs.controller';
import { ExecutionGraphsService } from './execution-graphs.service';
import { GraphRunnerController } from './graph-runner.controller';
import { GraphRunnerService } from './graph-runner.service';
import { GraphTriggerHooksController, GraphTriggersController } from './graph-triggers.controller';
import { GraphTriggersService } from './graph-triggers.service';
import { CommandCenterModule } from '../command-center/command-center.module';
import { GraphNodeTasks } from './graph-node-tasks';
import { GraphReleaseInspectionService } from './graph-release-inspection.service';
import { GraphFlowCatalogController } from './graph-flow-catalog.controller';
import { FlowWorkspaceService } from './flow-workspace.service';
import { SimplifiedFlowRunService } from './simplified-flow-run.service';
import { GraphAiProposalController } from './graph-ai-proposal.controller';

@Module({
  imports: [PipelinesModule, CommandCenterModule],
  controllers: [
    RebuildController,
    ExecutionGraphsController,
    GraphAiProposalController,
    GraphRunnerController,
    GraphTriggersController,
    GraphTriggerHooksController,
    GraphFlowCatalogController,
  ],
  providers: [
    ImageRebuilds,
    RebuildOrigins,
    RebuildContext,
    ExecutionGraphsService,
    GraphRunnerService,
    GraphTriggersService,
    GraphNodeTasks,
    FlowWorkspaceService,
    SimplifiedFlowRunService,
    GraphReleaseInspectionService,
  ],
  exports: [GraphRunnerService],
})
export class ExecutionGraphsModule {}
