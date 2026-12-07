import {
  Body,
  Controller,
  ForbiddenException,
  Get,
  Module,
  Param,
  ParseUUIDPipe,
  Post,
  Query,
  Req,
  Sse,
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
import { AuthService } from '../auth/auth.service';

class LogWindow implements ServiceLogQuery {
  @IsOptional() @IsUUID() serverId?: string;
  @IsOptional() @IsUUID() sourceId?: string;
  @IsOptional() @IsString() @MaxLength(180) instance?: string;
  @IsOptional() @Type(() => Number) @IsInt() @Min(0) @Max(Number.MAX_SAFE_INTEGER) from?: number;
  @IsOptional() @Type(() => Number) @IsInt() @Min(0) @Max(Number.MAX_SAFE_INTEGER) to?: number;
  @IsOptional() @Type(() => Number) @IsInt() @Min(1) @Max(200) limit?: number;
}
class QueryLogs extends LogWindow {
  @IsOptional() @IsString() @MaxLength(90) before?: string;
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
  constructor(
    private readonly logs: ServiceLogsService,
    private readonly auth: AuthService,
  ) {}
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
  @Sse('stream') stream(
    @Param('projectId', ParseUUIDPipe) projectId: string,
    @Param('serviceId', ParseUUIDPipe) serviceId: string,
    @Query() query: LogWindow,
    @Req() request: AuthRequest,
  ) {
    const token = request.cookies?.veyops_session;
    return this.logs.stream(projectId, serviceId, query, async () => {
      const user = await this.auth.resolve(token);
      if (user.mustChangePassword) throw new ForbiddenException('请先修改密码');
    });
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
