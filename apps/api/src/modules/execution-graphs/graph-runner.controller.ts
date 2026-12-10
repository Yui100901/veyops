import {
  BadRequestException,
  Body,
  Controller,
  Delete,
  Get,
  Param,
  ParseUUIDPipe,
  Post,
  Query,
  Req,
  Res,
  HttpException,
} from '@nestjs/common';
import { Type } from 'class-transformer';
import type { Response } from 'express';
import { TargetBatchError } from '../../core/target-batch-error';
import { ExecutionPlanIssueError } from '../../core/execution-plan-issue';
import {
  ArrayMaxSize,
  ArrayMinSize,
  ArrayUnique,
  IsArray,
  IsIn,
  IsInt,
  IsObject,
  IsOptional,
  IsString,
  IsUUID,
  Matches,
  MaxLength,
  Min,
  ValidateNested,
  ValidateBy,
  isUUID,
} from 'class-validator';
import { Roles } from '../auth/auth.decorators';
import type { AuthRequest } from '../auth/auth.guard';
import { DeploymentSelectionDto } from '../deployment-targets/deployment-selection';
import { GraphRunnerService } from './graph-runner.service';
import { GraphReleaseInspectionService } from './graph-release-inspection.service';

export class GraphInputsDto extends DeploymentSelectionDto {
  @IsOptional() @IsObject() parameters?: Record<string, unknown>;
  @IsOptional() @IsString() @MaxLength(500) value?: string;
  @IsOptional() @IsUUID() environmentId?: string;
  @IsOptional() @Matches(/^(?:[a-f0-9]{40}|[a-f0-9]{64})$/i) commitSha?: string;
  @IsOptional()
  @IsArray()
  @ArrayMinSize(1)
  @ArrayMaxSize(100)
  @ArrayUnique()
  @IsUUID(undefined, { each: true })
  artifactIds?: string[];
}
export class GraphPreviewDto {
  @IsInt() @Min(1) version!: number;
  @IsOptional() @IsObject() @ValidateNested() @Type(() => GraphInputsDto) inputs?: GraphInputsDto;
}
export class GraphRunDto extends GraphPreviewDto {
  @Matches(/^[a-f0-9]{64}$/) expectedConfigurationHash!: string;
  @IsOptional() @IsObject() expectedPlanSections?: Record<string, string>;
  @Matches(/^[a-zA-Z0-9_-]{1,120}$/) idempotencyKey!: string;
}

class TargetBatchRunDto extends GraphRunDto {
  @IsOptional()
  @ValidateBy({
    name: 'targetHashes',
    validator: {
      validate(value: unknown) {
        if (!value || typeof value !== 'object' || Array.isArray(value)) return false;
        const entries = Object.entries(value);
        return (
          entries.length <= 100 &&
          entries.every(
            ([id, hash]) => isUUID(id) && typeof hash === 'string' && /^[a-f0-9]{64}$/.test(hash),
          )
        );
      },
      defaultMessage: () => '逐台预览摘要无效，请重新预览',
    },
  })
  expectedTargetHashes?: Record<string, string>;
}

export class GraphRunDefaultsDto {
  @IsInt() @Min(1) version!: number;
  @Matches(/^[a-zA-Z0-9_-]{1,120}$/) idempotencyKey!: string;
}
class BatchRetryDto {
  @Matches(/^[a-f0-9]{64}$/) expectedConfigurationHash!: string;
}

export class GraphApprovalDecisionDto {
  @IsIn(['APPROVE', 'REJECT']) decision!: 'APPROVE' | 'REJECT';
  @IsOptional() @Matches(/^[a-f0-9]{64}$/) expectedScopeHash?: string;
}

@Controller('projects/:id/execution-graph')
export class GraphRunnerController {
  constructor(
    private readonly runner: GraphRunnerService,
    private readonly inspections: GraphReleaseInspectionService,
  ) {}

  @Post('flows/:flowId/preview')
  @Roles('ADMIN', 'OPERATOR')
  preview(
    @Param('id', ParseUUIDPipe) projectId: string,
    @Param('flowId') flowId: string,
    @Body() body: GraphPreviewDto,
  ) {
    return this.runner.preview(projectId, flowId, body);
  }

  @Post('flows/:flowId/_preview-targets')
  @Roles('ADMIN', 'OPERATOR')
  resolvePreviewTargets(
    @Param('id', ParseUUIDPipe) projectId: string,
    @Param('flowId') flowId: string,
    @Body() body: GraphPreviewDto,
    @Req() req: AuthRequest,
  ) {
    return this.runner.resolvePreviewTargets(projectId, flowId, body, req.user.id);
  }

  @Post('flows/:flowId/_preview-targets/:batchId/:serverId')
  @Roles('ADMIN', 'OPERATOR')
  resolveTargetPreview(
    @Param('id', ParseUUIDPipe) projectId: string,
    @Param('flowId') flowId: string,
    @Param('serverId', ParseUUIDPipe) serverId: string,
    @Param('batchId', ParseUUIDPipe) batchId: string,
    @Req() req: AuthRequest,
  ) {
    return this.runner.resolveTargetPreview(projectId, flowId, batchId, serverId, req.user.id);
  }

  @Post('flows/:flowId/preview-targets')
  @Roles('ADMIN', 'OPERATOR')
  previewTargets(
    @Param('id', ParseUUIDPipe) projectId: string,
    @Param('flowId') flowId: string,
    @Body() body: GraphPreviewDto,
  ) {
    return this.runner.previewTargets(projectId, flowId, body);
  }

  @Post('flows/:flowId/preview-targets/stream')
  @Roles('ADMIN', 'OPERATOR')
  async streamTargetPreview(
    @Param('id', ParseUUIDPipe) projectId: string,
    @Param('flowId') flowId: string,
    @Body() body: GraphPreviewDto,
    @Res() res: Response,
  ) {
    const abort = new AbortController();
    const stop = () => abort.abort();
    res.once('close', stop);
    const send = (event: unknown) => {
      if (res.destroyed || res.writableEnded) return;
      if (!res.headersSent) {
        res
          .status(200)
          .set({
            'Content-Type': 'application/x-ndjson; charset=utf-8',
            'Cache-Control': 'no-store',
            'X-Accel-Buffering': 'no',
          })
          .flushHeaders();
      }
      res.write(JSON.stringify(event) + '\n');
    };
    try {
      const data = await this.runner.previewTargets(
        projectId,
        flowId,
        body,
        (progress) => send({ type: 'progress', ...progress }),
        abort.signal,
      );
      send({ type: 'result', data });
    } catch (err) {
      if (abort.signal.aborted) return;
      if (!res.headersSent) throw err;
      send({
        type: 'error',
        status: err instanceof HttpException ? err.getStatus() : 500,
        message: err instanceof HttpException ? err.message : '服务器核验失败，请检查服务日志',
        ...(err instanceof TargetBatchError && {
          failures: err.failures,
          planIssue: err.failures[0]?.planIssue,
        }),
        ...(err instanceof ExecutionPlanIssueError && { planIssue: err.issue }),
      });
    } finally {
      res.off('close', stop);
      if (res.headersSent && !res.destroyed && !res.writableEnded) res.end();
    }
  }

  @Post('flows/:flowId/run')
  @Roles('ADMIN', 'OPERATOR')
  run(
    @Param('id', ParseUUIDPipe) projectId: string,
    @Param('flowId') flowId: string,
    @Body() body: GraphRunDto,
    @Req() req: AuthRequest,
  ) {
    return this.runner.run(projectId, flowId, body, req.user.id);
  }

  @Post('flows/:flowId/run-targets')
  @Roles('ADMIN', 'OPERATOR')
  runTargets(
    @Param('id', ParseUUIDPipe) projectId: string,
    @Param('flowId') flowId: string,
    @Body() body: TargetBatchRunDto,
    @Req() req: AuthRequest,
  ) {
    return this.runner.runTargets(projectId, flowId, body, req.user.id);
  }

  @Post('flows/:flowId/run-defaults')
  @Roles('ADMIN', 'OPERATOR')
  runDefaults(
    @Param('id', ParseUUIDPipe) projectId: string,
    @Param('flowId') flowId: string,
    @Body() body: GraphRunDefaultsDto,
    @Req() req: AuthRequest,
  ) {
    return this.runner.runDefaults(projectId, flowId, body, req.user.id);
  }

  @Get('runs')
  list(
    @Param('id', ParseUUIDPipe) projectId: string,
    @Query('before', new ParseUUIDPipe({ optional: true })) before?: string,
  ) {
    return this.runner.list(projectId, before);
  }
  @Get('batches/:batch')
  batch(
    @Param('id', ParseUUIDPipe) projectId: string,
    @Param('batch', ParseUUIDPipe) batch: string,
  ) {
    return this.runner.releaseBatch(projectId, batch);
  }
  @Post('batches/:batch/members/:run/preview-retry')
  @Roles('ADMIN', 'OPERATOR')
  previewRetry(
    @Param('id', ParseUUIDPipe) projectId: string,
    @Param('batch', ParseUUIDPipe) batch: string,
    @Param('run', ParseUUIDPipe) run: string,
    @Req() req: AuthRequest,
  ) {
    return this.runner.retryBatchMember(projectId, batch, run, req.user.id);
  }
  @Post('batches/:batch/members/:run/retry')
  @Roles('ADMIN', 'OPERATOR')
  retry(
    @Param('id', ParseUUIDPipe) projectId: string,
    @Param('batch', ParseUUIDPipe) batch: string,
    @Param('run', ParseUUIDPipe) run: string,
    @Body() dto: BatchRetryDto,
    @Req() req: AuthRequest,
  ) {
    return this.runner.retryBatchMember(
      projectId,
      batch,
      run,
      req.user.id,
      dto.expectedConfigurationHash,
    );
  }

  @Get('runs/:runId')
  get(@Param('id', ParseUUIDPipe) projectId: string, @Param('runId', ParseUUIDPipe) runId: string) {
    return this.runner.get(projectId, runId);
  }

  @Delete('runs/:runId')
  @Roles('ADMIN', 'OPERATOR')
  remove(
    @Param('id', ParseUUIDPipe) projectId: string,
    @Param('runId', ParseUUIDPipe) runId: string,
    @Req() req: AuthRequest,
  ) {
    return this.runner.remove(projectId, runId, req.user);
  }

  @Get('runs/:runId/nodes/:nodeId/logs')
  nodeLogs(
    @Param('id', ParseUUIDPipe) projectId: string,
    @Param('runId', ParseUUIDPipe) runId: string,
    @Param('nodeId') nodeId: string,
    @Query('offset') offset?: string,
  ) {
    const position = Number(offset ?? 0);
    if (!Number.isSafeInteger(position) || position < 0)
      throw new BadRequestException('日志 offset 必须为非负整数');
    return this.runner.nodeLogs(projectId, runId, nodeId, position);
  }

  @Post('runs/:runId/nodes/:nodeId/decision')
  @Roles('ADMIN')
  decideApproval(
    @Param('id', ParseUUIDPipe) projectId: string,
    @Param('runId', ParseUUIDPipe) runId: string,
    @Param('nodeId') nodeId: string,
    @Body() body: GraphApprovalDecisionDto,
    @Req() req: AuthRequest,
  ) {
    return this.runner.decideApproval(
      projectId,
      runId,
      nodeId,
      body.decision,
      req.user.id,
      body.expectedScopeHash,
    );
  }

  @Post('runs/:runId/cancel')
  @Roles('ADMIN', 'OPERATOR')
  cancel(
    @Param('id', ParseUUIDPipe) projectId: string,
    @Param('runId', ParseUUIDPipe) runId: string,
    @Req() req: AuthRequest,
  ) {
    return this.runner.cancel(projectId, runId, req.user.id);
  }

  @Post('runs/:runId/nodes/:nodeId/targets/:serverId/inspect-release')
  @Roles('ADMIN', 'OPERATOR')
  inspectRelease(
    @Param('id', ParseUUIDPipe) projectId: string,
    @Param('runId', ParseUUIDPipe) runId: string,
    @Param('nodeId') nodeId: string,
    @Param('serverId', ParseUUIDPipe) serverId: string,
    @Req() req: AuthRequest,
  ) {
    return this.inspections.inspect(projectId, runId, nodeId, serverId, req.user);
  }
}
