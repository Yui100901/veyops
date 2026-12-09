import {
  Body,
  Controller,
  Get,
  Module,
  Param,
  ParseUUIDPipe,
  Patch,
  Post,
  Put,
  Query,
  Req,
} from '@nestjs/common';
import { Roles } from '../auth/auth.decorators';
import type { AuthRequest } from '../auth/auth.guard';
import { PinCopy, ProtectionInput, ProtectionPage } from './service-protection.dto';
import { PostgresProtectionEngine } from './postgres-protection-engine';
import { ServiceProtectionService } from './service-protection.service';
import { ServiceProtectionScheduler } from './service-protection-scheduler';

class Scope {
  constructor(
    readonly projectId: string,
    readonly serviceId: string,
  ) {}
}
@Controller('projects/:projectId/services/:serviceId/data-protection')
class ServiceProtectionController {
  constructor(private readonly service: ServiceProtectionService) {}
  @Get() detail(
    @Param('projectId', ParseUUIDPipe) p: string,
    @Param('serviceId', ParseUUIDPipe) s: string,
    @Req() req: AuthRequest,
  ) {
    return this.service.detail(new Scope(p, s), req.user.role === 'ADMIN');
  }
  @Get('copies') copies(
    @Param('projectId', ParseUUIDPipe) p: string,
    @Param('serviceId', ParseUUIDPipe) s: string,
    @Query() q: ProtectionPage,
  ) {
    return this.service.list(new Scope(p, s), 'copies', q.page ?? 1);
  }
  @Get('jobs') jobs(
    @Param('projectId', ParseUUIDPipe) p: string,
    @Param('serviceId', ParseUUIDPipe) s: string,
    @Query() q: ProtectionPage,
  ) {
    return this.service.list(new Scope(p, s), 'jobs', q.page ?? 1);
  }
  @Roles('ADMIN') @Put() save(
    @Param('projectId', ParseUUIDPipe) p: string,
    @Param('serviceId', ParseUUIDPipe) s: string,
    @Body() body: ProtectionInput,
    @Req() req: AuthRequest,
  ) {
    return this.service.save(new Scope(p, s), body, req.user.id);
  }
  @Roles('ADMIN', 'OPERATOR') @Post('backups') backup(
    @Param('projectId', ParseUUIDPipe) p: string,
    @Param('serviceId', ParseUUIDPipe) s: string,
    @Req() req: AuthRequest,
  ) {
    return this.service.submit(new Scope(p, s), 'BACKUP', null, req.user.id);
  }
  @Roles('ADMIN', 'OPERATOR') @Post('copies/:copyId/verify') verify(
    @Param('projectId', ParseUUIDPipe) p: string,
    @Param('serviceId', ParseUUIDPipe) s: string,
    @Param('copyId', ParseUUIDPipe) copy: string,
    @Req() req: AuthRequest,
  ) {
    return this.service.submit(new Scope(p, s), 'VERIFY', copy, req.user.id);
  }
  @Roles('ADMIN', 'OPERATOR') @Patch('copies/:copyId/pin') pin(
    @Param('projectId', ParseUUIDPipe) p: string,
    @Param('serviceId', ParseUUIDPipe) s: string,
    @Param('copyId', ParseUUIDPipe) copy: string,
    @Body() body: PinCopy,
    @Req() req: AuthRequest,
  ) {
    return this.service.pin(new Scope(p, s), copy, body.pinned, req.user.id);
  }
  @Roles('ADMIN', 'OPERATOR') @Post('cleanup') cleanup(
    @Param('projectId', ParseUUIDPipe) p: string,
    @Param('serviceId', ParseUUIDPipe) s: string,
    @Req() req: AuthRequest,
  ) {
    return this.service.submit(new Scope(p, s), 'CLEANUP', null, req.user.id);
  }
}
@Module({
  controllers: [ServiceProtectionController],
  providers: [ServiceProtectionService, PostgresProtectionEngine, ServiceProtectionScheduler],
  exports: [ServiceProtectionService, ServiceProtectionScheduler],
})
export class ServiceProtectionModule {}
