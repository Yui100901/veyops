import { Module } from '@nestjs/common';
import { CommandCenterModule } from '../command-center/command-center.module';
import { ExecutionGraphsModule } from '../execution-graphs/execution-graphs.module';
import { OperationPlansService } from './operation-plans.service';
import { OperationPlansController } from './operation-plans.controller';

@Module({
  imports: [CommandCenterModule, ExecutionGraphsModule],
  controllers: [OperationPlansController],
  providers: [OperationPlansService],
  exports: [OperationPlansService],
})
export class OperationPlansModule {}
