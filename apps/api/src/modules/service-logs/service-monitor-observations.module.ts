import { eventChanges } from './event-changes';
import type { AuthRequest } from '../auth/auth.guard';
import {
  BadRequestException,
  Controller,
  Get,
  Global,
  Module,
  Param,
  ParseUUIDPipe,
  Post,
  Query,
  Req,
} from '@nestjs/common';
import { Roles } from '../auth/auth.decorators';
import { DatabaseService } from '../../core/database/database.service';
import { samplingQueueMetrics } from './sampling-queue-metrics';
import { ServiceMonitorObservations } from './service-monitor-observations.service';
function limit(input: string | undefined) {
  if (input === undefined) return 20;
  if (!/^\d{1,3}$/.test(input) || Number(input) < 1 || Number(input) > 100)
    throw new BadRequestException('条数应为 1 至 100');
  return Number(input);
}
@Controller()
class ServiceMonitorObservationController {
  constructor(
    private readonly state: ServiceMonitorObservations,
    private readonly database: DatabaseService,
  ) {}
  @Get('service-monitor-events/:id/changes') changes(
    @Param('id', ParseUUIDPipe) id: string,
    @Req() req: AuthRequest,
    @Query('minutes') minutes?: string,
    @Query('scope') scope?: string,
    @Query('cursor') cursor?: string,
  ) {
    return eventChanges(
      this.database,
      id,
      req.user.role,
      Number(minutes ?? 30),
      scope ?? 'service',
      cursor,
    );
  }
  @Get('service-monitor-events/:id/context') context(@Param('id', ParseUUIDPipe) id: string) {
    return this.state.eventContext(id);
  }
  @Get('service-monitor-responses/:id/context') responseContext(
    @Param('id', ParseUUIDPipe) id: string,
  ) {
    return this.state.responseContext(id);
  }
  @Get('service-monitor-queues') @Roles('ADMIN', 'OPERATOR') queues() {
    return samplingQueueMetrics(this.database.db);
  }
  @Get('service-monitor-activity') activity(@Query('limit') count?: string) {
    return this.state.activity(limit(count));
  }
  @Get('service-monitors/:id/events') events(
    @Param('id', ParseUUIDPipe) id: string,
    @Query('limit') count?: string,
    @Query('locationId', new ParseUUIDPipe({ optional: true })) locationId?: string,
    @Query('cursor') cursor?: string,
    @Query('eventId', new ParseUUIDPipe({ optional: true })) eventId?: string,
  ) {
    return this.state.events(id, limit(count), locationId, cursor, eventId);
  }
  @Post('service-monitors/:id/refresh') @Roles('ADMIN', 'OPERATOR') refresh(
    @Param('id', ParseUUIDPipe) id: string,
    @Query('locationId', new ParseUUIDPipe({ optional: true })) locationId?: string,
  ) {
    return this.state.refresh(id, locationId);
  }
}
import { IncidentCases, IncidentController } from './incident-cases';
@Global()
@Module({
  providers: [ServiceMonitorObservations, IncidentCases],
  exports: [ServiceMonitorObservations],
  controllers: [ServiceMonitorObservationController, IncidentController],
})
export class ServiceMonitorObservationsModule {}
