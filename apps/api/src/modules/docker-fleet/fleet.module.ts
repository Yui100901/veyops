import { ServiceLogsModule } from '../service-logs/service-logs.module';
import { FleetEvidence, EvidenceController } from './evidence';
import { Body, Controller, Get, Module, Param, ParseUUIDPipe, Post, Req } from '@nestjs/common';
import {
  ArrayMaxSize,
  ArrayMinSize,
  ArrayUnique,
  IsArray,
  IsBoolean,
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
import type { AuthRequest } from '../auth/auth.guard';
import { Roles } from '../auth/auth.decorators';
import { DockerFleet, type FleetInput } from './fleet.service';
class Preview implements FleetInput {
  @IsIn(['SYNC', 'CLEAN', 'EXPORT']) kind!: FleetInput['kind'];
  @IsArray()
  @ArrayMinSize(1)
  @ArrayMaxSize(20)
  @ArrayUnique()
  @IsUUID('all', { each: true })
  servers!: string[];
  @IsArray()
  @ArrayMaxSize(40)
  @IsString({ each: true })
  @MaxLength(512, { each: true })
  refs!: string[];
  @Matches(/^linux\/(?:amd64|arm64|arm|386|ppc64le|s390x|riscv64)(?:\/v[0-9.]+)?$/)
  platform!: string;
  @IsString() @MaxLength(100) prefix!: string;
  @IsBoolean() replace!: boolean;
  @IsOptional() @IsUUID() sourceRegistry?: string;
  @IsOptional() @IsUUID() targetRegistry?: string;
  @IsBoolean() separate!: boolean;
}
class Confirm {
  @IsArray()
  @ArrayMinSize(1)
  @ArrayMaxSize(120)
  @ArrayUnique()
  @IsUUID('all', { each: true })
  items!: string[];
  @IsInt() @Min(0) @Max(1000) attempt!: number;
  @IsBoolean() volumes!: boolean;
  @IsOptional() @IsBoolean() failedOnly?: boolean;
}
class Protect {
  @IsBoolean() pin!: boolean;
}
@Controller('docker-fleet')
@Roles('ADMIN', 'OPERATOR')
class FleetController {
  constructor(private readonly service: DockerFleet) {}
  @Get() list() {
    return this.service.list();
  }
  @Get(':id') detail(@Param('id', ParseUUIDPipe) id: string) {
    return this.service.detail(id);
  }
  @Post('preview') preview(@Body() v: Preview, @Req() r: AuthRequest) {
    return this.service.preview(v, r.user.id);
  }
  @Post(':id/confirm') confirm(
    @Param('id', ParseUUIDPipe) id: string,
    @Body() v: Confirm,
    @Req() r: AuthRequest,
  ) {
    return this.service.confirm(
      id,
      v.items,
      v.attempt,
      v.volumes,
      r.user.id,
      r.user.role === 'ADMIN',
      v.failedOnly,
    );
  }
  @Post('items/:id/protect') @Roles('ADMIN') pin(
    @Param('id', ParseUUIDPipe) id: string,
    @Body() v: Protect,
    @Req() r: AuthRequest,
  ) {
    return this.service.pin(id, v.pin, r.user.id);
  }
  @Get('items/:id/download') download(
    @Param('id', ParseUUIDPipe) id: string,
    @Req() r: AuthRequest,
  ) {
    return this.service.download(id, r.user.id, r.user.role === 'ADMIN');
  }
}
@Module({
  imports: [ServiceLogsModule],
  providers: [DockerFleet, FleetEvidence],
  controllers: [FleetController, EvidenceController],
})
export class FleetModule {}
