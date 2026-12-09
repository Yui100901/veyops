import {
  Body,
  Controller,
  Get,
  Headers,
  Module,
  Param,
  ParseUUIDPipe,
  Post,
  Req,
} from '@nestjs/common';
import {
  IsBoolean,
  IsIn,
  IsInt,
  IsOptional,
  IsString,
  Matches,
  Max,
  MaxLength,
  Min,
  MinLength,
} from 'class-validator';
import { Public, Roles } from '../auth/auth.decorators';
import type { AuthRequest } from '../auth/auth.guard';
import { ExternalJobs } from './external-jobs.service';
class Timing {
  @IsString() @MinLength(1) @MaxLength(128) cron!: string;
  @IsString() @MinLength(1) @MaxLength(80) timeZone!: string;
}
class Create extends Timing {
  @IsString() @MaxLength(120) name!: string;
  @IsInt() @Min(0) @Max(10080) graceMinutes!: number;
  @IsBoolean() subscribe!: boolean;
}
class Control {
  @IsIn(['pause', 'resume', 'rotate', 'revoke']) action!: 'pause' | 'resume' | 'rotate' | 'revoke';
}
class Subscription {
  @IsBoolean() enabled!: boolean;
}
class Assignment {
  @IsInt() @Min(0) @Max(8640000000000000) plannedAt!: number;
}
class Report {
  @IsIn(['SUCCESS', 'FAILED']) result!: 'SUCCESS' | 'FAILED';
  @IsString() @IsOptional() @Matches(/\S/) @MaxLength(128) runId?: string;
  @IsInt() @IsOptional() @Min(0) @Max(8640000000000000) plannedAt?: number;
  @IsString() @IsOptional() @MaxLength(500) summary?: string;
}
@Controller()
class ExternalJobController {
  constructor(private readonly jobs: ExternalJobs) {}
  @Get('projects/:id/external-jobs') list(
    @Param('id', ParseUUIDPipe) id: string,
    @Req() req: AuthRequest,
  ) {
    return this.jobs.list(id, req.user.id);
  }
  @Post('external-jobs/preview') @Roles('ADMIN', 'OPERATOR') preview(@Body() b: Timing) {
    return this.jobs.preview(b.cron, b.timeZone);
  }
  @Post('services/:id/external-jobs') @Roles('ADMIN', 'OPERATOR') create(
    @Param('id', ParseUUIDPipe) id: string,
    @Body() b: Create,
    @Req() req: AuthRequest,
  ) {
    return this.jobs.create(id, b, req.user.id);
  }
  @Get('external-jobs/:id/history') history(@Param('id', ParseUUIDPipe) id: string) {
    return this.jobs.history(id);
  }
  @Post('external-jobs/:id/control') @Roles('ADMIN', 'OPERATOR') control(
    @Param('id', ParseUUIDPipe) id: string,
    @Body() b: Control,
    @Req() req: AuthRequest,
  ) {
    return this.jobs.configure(id, b.action, req.user.id);
  }
  @Post('external-jobs/:id/subscription') subscription(
    @Param('id', ParseUUIDPipe) id: string,
    @Body() b: Subscription,
    @Req() req: AuthRequest,
  ) {
    return this.jobs.configure(id, b.enabled ? 'subscribe' : 'unsubscribe', req.user.id);
  }
  @Post('external-jobs/:id/receipts/:receipt/assign') @Roles('ADMIN', 'OPERATOR') assign(
    @Param('id', ParseUUIDPipe) id: string,
    @Param('receipt', ParseUUIDPipe) receipt: string,
    @Body() b: Assignment,
  ) {
    return this.jobs.assign(id, receipt, b.plannedAt);
  }
  @Public('webhook') @Post('external-jobs/:id/report') report(
    @Param('id', ParseUUIDPipe) id: string,
    @Headers('x-veyops-job-token') token: string | undefined,
    @Body() b: Report,
  ) {
    return this.jobs.report(id, token, b);
  }
}
@Module({ controllers: [ExternalJobController], providers: [ExternalJobs] })
export class ExternalJobsModule {}
