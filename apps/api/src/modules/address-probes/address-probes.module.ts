import {
  Body,
  Controller,
  Get,
  Module,
  Param,
  ParseUUIDPipe,
  Patch,
  Post,
  Query,
  Req,
} from '@nestjs/common';
import { Type } from 'class-transformer';
import {
  IsArray,
  ArrayMaxSize,
  ArrayUnique,
  IsString,
  MaxLength,
  IsBoolean,
  IsInt,
  IsOptional,
  IsUUID,
  Max,
  Min,
  ValidateIf,
} from 'class-validator';
import { Roles } from '../auth/auth.decorators';
import type { AuthRequest } from '../auth/auth.guard';
import { AddressProbesService, type ProbeSettings } from './address-probes.service';
import { AddressProbeScheduler } from './address-probe-scheduler.service';
import { AddressProbeTransport } from './address-probe-transport.service';

import { AddressDiagnostics } from './address-diagnostics';
class DiagnosticInput {
  @IsBoolean() manager!: boolean;
  @IsArray() @ArrayUnique() @ArrayMaxSize(16) @IsUUID('all', { each: true }) serverIds!: string[];
  @IsString() @MaxLength(2048) url!: string;
  @IsInt() @Min(0) revision!: number;
}
class SettingsInput implements ProbeSettings {
  @IsBoolean() enabled!: boolean;
  @IsInt() @Min(0) expectedRevision!: number;
  @ValidateIf((_o, v) => v !== undefined) @IsString() @MaxLength(2048) expectedUrl?: string;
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
  constructor(
    private readonly probes: AddressProbesService,
    private readonly diagnostics: AddressDiagnostics,
  ) {}
  @Roles('ADMIN', 'OPERATOR') @Post('diagnostics') diagnose(
    @Param('id', ParseUUIDPipe) id: string,
    @Body() input: DiagnosticInput,
  ) {
    return this.diagnostics.start(id.toLowerCase(), input);
  }
  @Get('diagnostics') reports(
    @Param('id', ParseUUIDPipe) id: string,
    @Query() q: ProbeHistoryQuery,
  ) {
    return this.diagnostics.history(id.toLowerCase(), q.page ?? 1);
  }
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
  providers: [
    AddressDiagnostics,
    AddressProbesService,
    AddressProbeScheduler,
    AddressProbeTransport,
  ],
  exports: [AddressProbesService, AddressProbeScheduler],
})
export class AddressProbesModule {}
