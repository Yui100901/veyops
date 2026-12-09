import {
  Body,
  BadRequestException,
  type CanActivate,
  Controller,
  Delete,
  type ExecutionContext,
  ForbiddenException,
  Get,
  Injectable,
  Module,
  Param,
  Patch,
  ParseUUIDPipe,
  Post,
  Query,
  Req,
  Sse,
  UseGuards,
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
  isUUID,
  ValidateIf,
  ValidateNested,
  MinLength,
  Max,
  MaxLength,
  Min,
} from 'class-validator';
import { ServiceLogsService, type ServiceLogQuery } from './service-logs.service';
import { Roles } from '../auth/auth.decorators';
import type { AuthRequest } from '../auth/auth.guard';
import { AuthService } from '../auth/auth.service';
import { ServiceMonitorsService } from './service-monitors.service';
import { MonitorLocationInput } from './service-log-config';
import { MountInventoryController, MountInventories } from './mount-inventory.service';
import { RuntimeServicesController } from './runtime-services.controller';
import { RuntimeServices } from './runtime-services.service';
import { ServiceRuntimeDiscovery } from './service-runtime-discovery.service';

class LogWindow implements ServiceLogQuery {
  @IsOptional() @IsUUID() serverId?: string;
  @IsOptional() @IsUUID() sourceId?: string;
  @IsOptional() @IsString() @MaxLength(180) instance?: string;
  @IsOptional() @IsString() @MaxLength(200) q?: string;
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
@Injectable()
class ServiceLogStreamScopeGuard implements CanActivate {
  constructor(private readonly logs: ServiceLogsService) {}
  async canActivate(context: ExecutionContext) {
    const { projectId, serviceId } = context.switchToHttp().getRequest<{
      params: { projectId?: string; serviceId: string };
    }>().params;
    if (!isUUID(serviceId) || (projectId !== undefined && !isUUID(projectId)))
      throw new BadRequestException('资源标识无效');
    // A slow database lookup inside an SSE handler can finish after its HTTP headers are sent.
    await this.logs.requireService(projectId ?? null, serviceId);
    return true;
  }
}
@Controller(['projects/:projectId/services/:serviceId/logs', 'service-monitors/:serviceId/logs'])
class ServiceLogsController {
  constructor(
    private readonly logs: ServiceLogsService,
    private readonly auth: AuthService,
  ) {}
  @Get('sources') sources(
    @Param('projectId', new ParseUUIDPipe({ optional: true })) projectId: string | undefined,
    @Param('serviceId', ParseUUIDPipe) serviceId: string,
  ) {
    return this.logs.list(projectId ?? null, serviceId);
  }
  @Get('entries') entries(
    @Param('projectId', new ParseUUIDPipe({ optional: true })) projectId: string | undefined,
    @Param('serviceId', ParseUUIDPipe) serviceId: string,
    @Query() query: QueryLogs,
  ) {
    return this.logs.entries(projectId ?? null, serviceId, query);
  }
  @UseGuards(ServiceLogStreamScopeGuard)
  @Sse('stream')
  stream(
    @Param('projectId', new ParseUUIDPipe({ optional: true })) projectId: string | undefined,
    @Param('serviceId', ParseUUIDPipe) serviceId: string,
    @Query() query: LogWindow,
    @Req() request: AuthRequest,
  ) {
    const token = request.cookies?.veyops_session;
    return this.logs.stream(projectId ?? null, serviceId, query, async () => {
      const user = await this.auth.resolve(token);
      if (user.mustChangePassword) throw new ForbiddenException('请先修改密码');
    });
  }
  @Post('refresh') @Roles('ADMIN', 'OPERATOR') refresh(
    @Param('projectId', new ParseUUIDPipe({ optional: true })) projectId: string | undefined,
    @Param('serviceId', ParseUUIDPipe) serviceId: string,
    @Body() input: RefreshLogs,
    @Req() request: AuthRequest,
  ) {
    return this.logs.refresh(projectId ?? null, serviceId, input.sourceIds, request.user.id);
  }
}
class CreateMonitor {
  @IsString() @MinLength(1) @MaxLength(100) name!: string;
  @IsOptional() @IsUUID() projectId?: string;
  @IsOptional() @IsUUID() serviceId?: string;
  @IsArray()
  @ArrayNotEmpty()
  @ArrayMaxSize(100)
  @ValidateNested({ each: true })
  @Type(() => MonitorLocationInput)
  locations!: MonitorLocationInput[];
}
class UpdateMonitor {
  @IsInt() @Min(0) expectedRevision!: number;
  @IsOptional() @IsString() @MinLength(1) @MaxLength(100) name?: string;
  @ValidateIf((_o, value) => value !== undefined)
  @IsArray()
  @ArrayMaxSize(100)
  @ValidateNested({ each: true })
  @Type(() => MonitorLocationInput)
  locations?: MonitorLocationInput[];
}
@Controller('service-monitors')
class ServiceMonitorsController {
  constructor(
    private readonly monitors: ServiceMonitorsService,
    private readonly discovery: ServiceRuntimeDiscovery,
  ) {}
  @Get(':id/discovery') discoveryIssues(@Param('id', ParseUUIDPipe) id: string) {
    return this.discovery.listIssues(id);
  }
  @Post(':id/discovery/:serverId/retry') @Roles('ADMIN', 'OPERATOR') retryDiscovery(
    @Param('id', ParseUUIDPipe) id: string,
    @Param('serverId', ParseUUIDPipe) serverId: string,
  ) {
    return this.discovery.retry(id, serverId);
  }
  @Get() list() {
    return this.monitors.list();
  }
  @Get(':id') get(@Param('id', ParseUUIDPipe) id: string) {
    return this.monitors.get(id);
  }
  @Post() @Roles('ADMIN', 'OPERATOR') create(
    @Body() input: CreateMonitor,
    @Req() req: AuthRequest,
  ) {
    return this.monitors.save(input, req.user.id);
  }
  @Patch(':id') @Roles('ADMIN', 'OPERATOR') update(
    @Param('id', ParseUUIDPipe) id: string,
    @Body() input: UpdateMonitor,
    @Req() req: AuthRequest,
  ) {
    return this.monitors.save(input, req.user.id, id);
  }
  @Delete(':id') @Roles('ADMIN', 'OPERATOR') remove(
    @Param('id', ParseUUIDPipe) id: string,
    @Req() req: AuthRequest,
  ) {
    return this.monitors.remove(id, req.user.id);
  }
}
@Module({
  exports:[RuntimeServices],
  controllers: [
    ServiceLogsController,
    ServiceMonitorsController,
    RuntimeServicesController,
    MountInventoryController,
  ],
  providers: [
    ServiceLogsService,
    ServiceMonitorsService,
    ServiceLogStreamScopeGuard,
    RuntimeServices,
    MountInventories,
    ServiceRuntimeDiscovery,
  ],
})
export class ServiceLogsModule {}
