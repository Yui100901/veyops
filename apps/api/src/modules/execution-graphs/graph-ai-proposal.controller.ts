import {
  BadRequestException,
  Body,
  Controller,
  Param,
  ParseUUIDPipe,
  Post,
  Req,
} from '@nestjs/common';
import { Type } from 'class-transformer';
import {
  Allow,
  ArrayMaxSize,
  ArrayUnique,
  IsArray,
  IsIn,
  IsObject,
  IsString,
  IsUUID,
  Matches,
  MaxLength,
  MinLength,
  ValidateIf,
  ValidateNested,
} from 'class-validator';
import {
  ArtifactDefinitionsService,
  CreateArtifactDefinitionDto,
} from '../artifacts/artifact-definitions.service';
import { Roles } from '../auth/auth.decorators';
import type { AuthRequest } from '../auth/auth.guard';
import { ProjectsService } from '../projects/projects.service';
import {
  ExpectedGraphRevisionDto,
  GraphCanvas,
  type GraphNode,
} from './execution-graph-definition';
import { ExecutionGraphsService } from './execution-graphs.service';

class ProposedServiceDto {
  @IsUUID() id!: string;
  @IsString() @MinLength(1) @MaxLength(100) name!: string;
  @IsString() @Matches(/^[a-z0-9][a-z0-9-]{0,62}$/) slug!: string;
  @IsIn(['WEB', 'API', 'WORKER', 'SCHEDULED_JOB', 'STATIC_SITE', 'DOCKER_SERVICE', 'CUSTOM'])
  serviceType!: string;
  @Allow() addresses?: unknown;
}

class ProposedArtifactDto extends CreateArtifactDefinitionDto {
  @IsUUID() id!: string;
}

class ApplyAiGraphDraftDto extends ExpectedGraphRevisionDto {
  @IsObject() @ValidateNested() @Type(() => GraphCanvas) canvas!: GraphCanvas;
  @ValidateIf((_dto, value) => value !== undefined)
  @IsObject()
  @ValidateNested()
  @Type(() => ProposedServiceDto)
  proposedService?: ProposedServiceDto;
  @ValidateIf((_dto, value) => value !== undefined)
  @IsArray()
  @ArrayMaxSize(20)
  @ArrayUnique((artifact: ProposedArtifactDto) => artifact?.id)
  @ValidateNested({ each: true })
  @Type(() => ProposedArtifactDto)
  proposedArtifacts?: ProposedArtifactDto[];
}

@Controller('projects/:projectId/execution-graph/ai-draft')
@Roles('ADMIN', 'OPERATOR')
export class GraphAiProposalController {
  constructor(
    private readonly graphs: ExecutionGraphsService,
    private readonly projects: ProjectsService,
    private readonly artifacts: ArtifactDefinitionsService,
  ) {}

  @Post('apply')
  apply(
    @Param('projectId', ParseUUIDPipe) projectId: string,
    @Body() input: ApplyAiGraphDraftDto,
    @Req() request: AuthRequest,
  ) {
    const { canvas, proposedService, proposedArtifacts = [] } = input;
    if (canvas.model !== 'FLOW_V2' || canvas.endpoints.length !== 1 || canvas.templates.length)
      throw new BadRequestException('每次应用只接受一条简化执行链');
    const endpoint = canvas.endpoints[0]!;
    const start = canvas.nodes.find(({ id }) => id === endpoint.startId);
    const end = canvas.nodes.find(({ id }) => id === endpoint.endId);
    if (!start || !end || start.type !== 'START' || end.type !== 'END')
      throw new BadRequestException('执行链缺少有效的开始或结束节点');
    const originalServiceId = start.start?.release?.serviceId;
    const references = new Set(
      end.finish?.artifacts?.map(({ artifactDefinitionId }) => artifactDefinitionId),
    );
    if (proposedService && originalServiceId !== proposedService.id)
      throw new BadRequestException('执行链未引用该服务');
    if (proposedArtifacts.some(({ id }) => !references.has(id)))
      throw new BadRequestException('执行链未登记建议的产物');

    return this.graphs.appendDraft(
      projectId,
      input.expectedRevision,
      request.user.id,
      async (tx) => {
        const serviceId = proposedService
          ? (
              await this.projects.service(
                projectId,
                proposedService,
                request.user.id,
                undefined,
                tx,
              )
            ).id
          : originalServiceId;
        const artifactIds = new Map<string, string>();
        for (const definition of proposedArtifacts) {
          const saved = await this.artifacts.create(
            projectId,
            {
              ...definition,
              serviceIds: serviceId ? [serviceId] : [],
            },
            request.user.id,
            tx,
          );
          artifactIds.set(definition.id, saved.id);
        }
        const remap = <T extends { artifactDefinitionId: string }>(item: T) => ({
          ...item,
          artifactDefinitionId:
            artifactIds.get(item.artifactDefinitionId) ?? item.artifactDefinitionId,
        });
        const nodes = canvas.nodes.map((node): GraphNode => {
          if (node.id === start.id && node.start)
            return {
              ...node,
              start: {
                ...node.start,
                ...(serviceId && { release: { serviceId } }),
                artifacts: node.start.artifacts?.map(remap),
              },
            };
          if (node.id === end.id && node.finish)
            return {
              ...node,
              finish: { ...node.finish, artifacts: node.finish.artifacts?.map(remap) },
            };
          return node;
        });
        return { ...canvas, nodes };
      },
    );
  }
}
