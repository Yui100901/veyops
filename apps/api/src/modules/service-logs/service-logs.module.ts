import {
  Body,
  Controller,
  Get,
  Module,
  Param,
  ParseUUIDPipe,
  Post,
  Query,
  Req,
} from '@nestjs/common';
import { Type } from 'class-transformer';
import {
  ArrayMaxSize,
  ArrayNotEmpty,
  ArrayUnique,
  IsArray,
  IsInt,
  IsOptional,
  IsString,
  IsUUID,
  Max,
  MaxLength,
  Min,
} from 'class-validator';
import { ServiceLogsService, type ServiceLogQuery } from './service-logs.service';
import { Roles } from '../auth/auth.decorators';
import type { AuthRequest } from '../auth/auth.guard';

class QueryLogs implements ServiceLogQuery {
  @IsOptional() @IsUUID() serverId?: string;
  @IsOptional() @IsUUID() sourceId?: string;
  @IsOptional() @IsString() @MaxLength(180) instance?: string;
  @IsOptional() @Type(() => Number) @IsInt() @Min(0) @Max(Number.MAX_SAFE_INTEGER) from?: number;
  @IsOptional() @Type(() => Number) @IsInt() @Min(0) @Max(Number.MAX_SAFE_INTEGER) to?: number;
  @IsOptional() @IsString() @MaxLength(90) before?: string;
  @IsOptional() @Type(() => Number) @IsInt() @Min(1) @Max(200) limit?: number;
}
class RefreshLogs {
  @IsOptional()
  @IsArray()
  @ArrayUnique()
  @ArrayNotEmpty()
  @ArrayMaxSize(100)
  @IsUUID('all', { each: true })
  sourceIds?: string[];
}
@Controller('projects/:projectId/services/:serviceId/logs')
class ServiceLogsController {
  constructor(private readonly logs: ServiceLogsService) {}
  @Get('sources') sources(
    @Param('projectId', ParseUUIDPipe) projectId: string,
    @Param('serviceId', ParseUUIDPipe) serviceId: string,
  ) {
    return this.logs.list(projectId, serviceId);
  }
  @Get('entries') entries(
    @Param('projectId', ParseUUIDPipe) projectId: string,
    @Param('serviceId', ParseUUIDPipe) serviceId: string,
    @Query() query: QueryLogs,
  ) {
    return this.logs.entries(projectId, serviceId, query);
  }
  @Post('refresh') @Roles('ADMIN', 'OPERATOR') refresh(
    @Param('projectId', ParseUUIDPipe) projectId: string,
    @Param('serviceId', ParseUUIDPipe) serviceId: string,
    @Body() input: RefreshLogs,
    @Req() request: AuthRequest,
  ) {
    return this.logs.refresh(projectId, serviceId, input.sourceIds, request.user.id);
  }
}
@Module({ controllers: [ServiceLogsController], providers: [ServiceLogsService] })
export class ServiceLogsModule {}
