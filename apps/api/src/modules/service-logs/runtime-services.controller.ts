import { Body, Controller, Get, Param, ParseUUIDPipe, Post, Query, Req } from '@nestjs/common';
import { Type } from 'class-transformer';
import {
  IsIn,
  IsInt,
  IsOptional,
  IsString,
  IsUUID,
  Matches,
  Max,
  MaxLength,
  Min,
} from 'class-validator';
import { Roles } from '../auth/auth.decorators';
import type { AuthRequest } from '../auth/auth.guard';
import type { ServiceLogType } from './service-log-config';
import type { RuntimeAction } from './host-runtime-inventory';
import { RuntimeServices } from './runtime-services.service';

class RuntimeFilter {
  @IsOptional() @IsIn(['DOCKER', 'SYSTEMD']) type?: ServiceLogType;
}
class RuntimeInstance {
  @IsIn(['DOCKER', 'SYSTEMD']) type!: ServiceLogType;
  @IsString() @MaxLength(255) id!: string;
}
class RuntimeLogQuery extends RuntimeInstance {
  @IsOptional() @Matches(/^[a-f0-9]{64}$/) cursor?: string;
  @IsOptional() @Type(() => Number) @IsInt() @Min(1) @Max(200) limit?: number;
}
class RuntimeOperation extends RuntimeInstance {
  @IsUUID() requestId!: string;
  @IsOptional() @Matches(/^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,127}$/) newName?: string;
  @IsIn(['START', 'STOP', 'RESTART', 'RENAME', 'REMOVE']) action!: RuntimeAction;
}
@Controller('servers/:serverId/runtime-services')
export class RuntimeServicesController {
  constructor(private readonly services: RuntimeServices) {}
  @Get() list(@Param('serverId', ParseUUIDPipe) serverId: string, @Query() query: RuntimeFilter) {
    return this.services.list(serverId, query.type);
  }
  @Get('container-config') config(
    @Param('serverId', ParseUUIDPipe) serverId: string,
    @Query('ids') ids: string,
  ) {
    return this.services.containerConfigs(serverId, ids);
  }
  @Get('logs') logs(
    @Param('serverId', ParseUUIDPipe) serverId: string,
    @Query() query: RuntimeLogQuery,
    @Req() req: AuthRequest,
  ) {
    return this.services.tail(
      serverId,
      query.type,
      query.id,
      query.limit ?? 50,
      req.user.role,
      query.cursor,
    );
  }
  @Post('actions')
  @Roles('ADMIN', 'OPERATOR')
  control(
    @Param('serverId', ParseUUIDPipe) serverId: string,
    @Body() input: RuntimeOperation,
    @Req() req: AuthRequest,
  ) {
    return this.services.control(
      serverId,
      input.type,
      input.id,
      input.action,
      req.user.id,
      input.requestId,
      input.newName,
    );
  }
  @Get('actions')
  history(@Param('serverId', ParseUUIDPipe) serverId: string) {
    return this.services.operations(serverId);
  }
  @Get('actions/:id')
  operation(
    @Param('serverId', ParseUUIDPipe) serverId: string,
    @Param('id', ParseUUIDPipe) id: string,
  ) {
    return this.services.operation(serverId, id);
  }
  @Post('actions/:id/check')
  @Roles('ADMIN', 'OPERATOR')
  check(
    @Param('serverId', ParseUUIDPipe) serverId: string,
    @Param('id', ParseUUIDPipe) id: string,
  ) {
    return this.services.inspectOperation(serverId, id);
  }
}
