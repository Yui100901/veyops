import {
  Body,
  Controller,
  Get,
  Module,
  Param,
  ParseUUIDPipe,
  Patch,
  Query,
  Req,
} from '@nestjs/common';
import { Type } from 'class-transformer';
import { IsBoolean, IsInt, IsOptional, IsUUID, Max, Min, ValidateIf } from 'class-validator';
import { Roles } from '../auth/auth.decorators';
import type { AuthRequest } from '../auth/auth.guard';
import { AddressProbesService, type ProbeSettings } from './address-probes.service';
import { AddressProbeScheduler } from './address-probe-scheduler.service';
import { AddressProbeTransport } from './address-probe-transport.service';

class SettingsInput implements ProbeSettings {
  @IsBoolean() enabled!: boolean;
  @IsInt() @Min(0) expectedRevision!: number;
  @ValidateIf((_o, v) => v !== null) @IsUUID() serverId!: string | null;
  @IsInt() @Min(30) @Max(86400) intervalSeconds!: number;
  @IsInt() @Min(1) @Max(20) failureThreshold!: number;
  @IsInt() @Min(1) @Max(365) certificateWarningDays!: number;
}
class ProbeHistoryQuery {
  @IsOptional() @Type(() => Number) @IsInt() @Min(1) @Max(1000000) page?: number;
}
@Controller('service-addresses/:id/probe')
class AddressProbesController {
  constructor(private readonly probes: AddressProbesService) {}
  @Get() get(@Param('id', ParseUUIDPipe) id: string) {
    return this.probes.get(id.toLowerCase());
  }
  @Roles('ADMIN', 'OPERATOR')
  @Patch()
  configure(
    @Param('id', ParseUUIDPipe) id: string,
    @Body() body: SettingsInput,
    @Req() req: AuthRequest,
  ) {
    return this.probes.configure(id.toLowerCase(), body, req.user.id);
  }
  @Get('history') history(
    @Param('id', ParseUUIDPipe) id: string,
    @Query() query: ProbeHistoryQuery,
  ) {
    return this.probes.history(id.toLowerCase(), query.page ?? 1);
  }
}
@Module({
  controllers: [AddressProbesController],
  providers: [AddressProbesService, AddressProbeScheduler, AddressProbeTransport],
  exports: [AddressProbesService, AddressProbeScheduler],
})
export class AddressProbesModule {}
