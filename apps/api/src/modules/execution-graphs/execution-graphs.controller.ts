import {
  BadRequestException,
  Body,
  Controller,
  Get,
  Param,
  ParseIntPipe,
  ParseUUIDPipe,
  Post,
  Put,
  Req,
} from '@nestjs/common';
import { Roles } from '../auth/auth.decorators';
import type { AuthRequest } from '../auth/auth.guard';
import {
  ExpectedGraphRevisionDto,
  SaveGraphDraftDto,
  ValidateGraphDraftDto,
} from './execution-graph-definition';
import { ExecutionGraphsService } from './execution-graphs.service';
import { GraphCompileError, graphCatalog } from './graph-fields';
import { ExecutionPlanIssueError } from '../../core/execution-plan-issue';
import { ExpandGraphTemplateDto, simplifiedFlowTemplates } from './graph-flow-templates';
import { prepareDraftCanvas } from './execution-graph-canvas';
import { FirstReleaseDto } from './graph-first-release';

@Controller('projects/:projectId/execution-graph')
export class ExecutionGraphsController {
  constructor(private readonly graphs: ExecutionGraphsService) {}

  @Post('versions/:version/retire')
  @Roles('ADMIN', 'OPERATOR')
  retire(
    @Param('projectId', ParseUUIDPipe) projectId: string,
    @Param('version', ParseIntPipe) version: number,
    @Req() req: AuthRequest,
  ) {
    return this.graphs.retire(projectId, version, req.user.id);
  }

  @Get()
  get(@Param('projectId', ParseUUIDPipe) projectId: string) {
    return this.graphs.get(projectId);
  }
  @Get('catalog')
  async catalog(@Param('projectId', ParseUUIDPipe) projectId: string) {
    await this.graphs.get(projectId);
    return { ...graphCatalog, flowTemplates: simplifiedFlowTemplates };
  }
  @Post('draft/first-release')
  @Roles('ADMIN', 'OPERATOR')
  firstRelease(
    @Param('projectId', ParseUUIDPipe) projectId: string,
    @Body() input: FirstReleaseDto,
    @Req() req: AuthRequest,
  ) {
    return this.graphs.firstRelease(projectId, input, req.user.id);
  }
  @Post('draft/templates/expand')
  @Roles('ADMIN', 'OPERATOR')
  expandTemplate(
    @Param('projectId', ParseUUIDPipe) projectId: string,
    @Body() input: ExpandGraphTemplateDto,
  ) {
    return this.graphs.expandTemplate(projectId, input);
  }
  @Post('_draft-fields')
  @Roles('ADMIN', 'OPERATOR')
  async draftFields(
    @Param('projectId', ParseUUIDPipe) projectId: string,
    @Body() input: ValidateGraphDraftDto,
  ) {
    await this.graphs.get(projectId);
    if (input.definition.canvas?.model !== 'FLOW_V2')
      throw new BadRequestException('执行图仅支持 FLOW_V2 画布');
    return prepareDraftCanvas(input.definition.canvas);
  }

  @Post('validate')
  @Roles('ADMIN', 'OPERATOR')
  validate(
    @Param('projectId', ParseUUIDPipe) projectId: string,
    @Body() input: ValidateGraphDraftDto,
  ) {
    return this.graphs.validate(projectId, input.definition);
  }
  @Put('draft')
  @Roles('ADMIN', 'OPERATOR')
  save(
    @Param('projectId', ParseUUIDPipe) projectId: string,
    @Body() input: SaveGraphDraftDto,
    @Req() req: AuthRequest,
  ) {
    return this.graphs.save(projectId, input, req.user.id);
  }
  @Post('publish')
  @Roles('ADMIN', 'OPERATOR')
  async publish(
    @Param('projectId', ParseUUIDPipe) projectId: string,
    @Body() input: ExpectedGraphRevisionDto,
    @Req() req: AuthRequest,
  ) {
    try {
      return await this.graphs.publish(projectId, input.expectedRevision, req.user.id);
    } catch (error) {
      if (!(error instanceof GraphCompileError)) throw error;
      throw new ExecutionPlanIssueError({ code: 'CONFIGURATION', ...error.issue });
    }
  }

  @Post('_publication-fields')
  @Roles('ADMIN', 'OPERATOR')
  candidate(
    @Param('projectId', ParseUUIDPipe) projectId: string,
    @Body() input: ExpectedGraphRevisionDto,
  ) {
    return this.graphs.publicationCandidate(projectId, input.expectedRevision);
  }

  @Post('versions/:version/_restore-fields')
  @Roles('ADMIN', 'OPERATOR')
  restoreCandidate(
    @Param('projectId', ParseUUIDPipe) projectId: string,
    @Param('version', ParseIntPipe) version: number,
    @Body() input: ExpectedGraphRevisionDto,
  ) {
    return this.graphs.publicationCandidate(projectId, input.expectedRevision, version);
  }

  @Post('publication-impact')
  @Roles('ADMIN', 'OPERATOR')
  impact(
    @Param('projectId', ParseUUIDPipe) projectId: string,
    @Body() input: ExpectedGraphRevisionDto,
  ) {
    return this.graphs.publicationImpact(projectId, input.expectedRevision);
  }
  @Get('versions')
  versions(@Param('projectId', ParseUUIDPipe) projectId: string) {
    return this.graphs.versions(projectId);
  }
  @Get('versions/:version')
  version(
    @Param('projectId', ParseUUIDPipe) projectId: string,
    @Param('version', ParseIntPipe) version: number,
  ) {
    return this.graphs.version(projectId, version);
  }
  @Post('versions/:version/restore')
  @Roles('ADMIN', 'OPERATOR')
  restore(
    @Param('projectId', ParseUUIDPipe) projectId: string,
    @Param('version', ParseIntPipe) version: number,
    @Body() input: ExpectedGraphRevisionDto,
    @Req() req: AuthRequest,
  ) {
    return this.graphs.restore(projectId, version, input.expectedRevision, req.user.id);
  }
}
