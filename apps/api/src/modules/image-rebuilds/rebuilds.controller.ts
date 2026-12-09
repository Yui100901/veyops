import { Body, Controller, Get, Param, ParseUUIDPipe, Post, Req } from '@nestjs/common';
import { Type } from 'class-transformer';
import {
  ArrayMaxSize,
  IsArray,
  IsBoolean,
  IsObject,
  ValidateIf,
  ValidateNested,
  IsIn,
  IsOptional,
  IsString,
  IsUUID,
  Matches,
  MaxLength,
} from 'class-validator';
import { Roles } from '../auth/auth.decorators';
import type { AuthRequest } from '../auth/auth.guard';
import { ImageRebuilds } from './rebuilds.service';
import { RebuildOrigins } from './rebuild-origin.service';
class BuildArgInput {
  @IsString() @Matches(/^[A-Za-z_][A-Za-z0-9_]{0,127}$/) name!: string;
  @IsUUID() environmentSetId!: string;
  @IsString() @Matches(/^[A-Za-z_][A-Za-z0-9_]{0,127}$/) key!: string;
}

class ExecuteInput {
  @ValidateIf((_object, value) => value !== undefined)
  @IsBoolean()
  acceptBuildArgChanges?: boolean;
}

class PreviewInput {
  @ValidateIf((_object, value) => value !== undefined)
  @IsArray()
  @ArrayMaxSize(32)
  @IsObject({ each: true })
  @ValidateNested({ each: true })
  @Type(() => BuildArgInput)
  buildArgs?: BuildArgInput[];
  @IsOptional() @IsUUID() artifactId?: string;
  @IsOptional() @IsUUID() serverId?: string;
  @IsOptional() @Matches(/^sha256:[0-9a-f]{64}$/) imageId?: string;
  @IsOptional() @IsUUID() definitionId?: string;
  @IsOptional() @IsIn(['WORKSPACE', 'GIT']) mode?: 'WORKSPACE' | 'GIT';
  @IsOptional() @IsUUID() workspaceId?: string;
  @IsOptional() @IsUUID() repositoryId?: string;
  @IsOptional() @IsString() @MaxLength(255) revision?: string;
  @IsOptional() @IsIn(['BRANCH', 'TAG', 'COMMIT']) revisionType?: 'BRANCH' | 'TAG' | 'COMMIT';
  @IsOptional() @IsString() @MaxLength(300) contextPath?: string;
  @IsOptional() @IsString() @MaxLength(300) dockerfile?: string;
}
@Controller('projects/:projectId/image-rebuilds')
export class RebuildController {
  constructor(
    private readonly service: ImageRebuilds,
    private readonly origins: RebuildOrigins,
  ) {}
  @Get('artifacts/:id') history(
    @Param('projectId', ParseUUIDPipe) project: string,
    @Param('id', ParseUUIDPipe) id: string,
  ) {
    return this.origins.history(project, id);
  }
  @Get('servers/:server/images/:image') fromServer(
    @Param('projectId', ParseUUIDPipe) project: string,
    @Param('server', ParseUUIDPipe) server: string,
    @Param('image') image: string,
  ) {
    return this.origins.fromServerImage(project, server, image);
  }
  @Post('preview')
  @Roles('ADMIN', 'OPERATOR')
  preview(
    @Param('projectId', ParseUUIDPipe) project: string,
    @Body() dto: PreviewInput,
    @Req() req: AuthRequest,
  ) {
    return this.service.preview(project, dto, req.user.id);
  }
  @Post(':id/execute')
  @Roles('ADMIN', 'OPERATOR')
  execute(
    @Param('projectId', ParseUUIDPipe) project: string,
    @Param('id', ParseUUIDPipe) id: string,
    @Body() dto: ExecuteInput,
    @Req() req: AuthRequest,
  ) {
    return this.service.submit(project, id, req.user.id, dto?.acceptBuildArgChanges === true);
  }
}
