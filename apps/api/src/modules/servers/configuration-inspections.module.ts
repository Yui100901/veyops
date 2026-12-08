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
  StreamableFile,
} from '@nestjs/common';
import { Roles } from '../auth/auth.decorators';
import type { AuthRequest } from '../auth/auth.guard';
import { ConfigurationInspectionsService } from './configuration-inspections.service';
import { ConfigurationSchedulerService } from './configuration-scheduler.service';
import {
  ConfirmBaselineInput,
  InspectionInput,
  InspectionQuery,
  UpdateInspectionScheduleInput,
} from './configuration-inspections.dto';

@Controller('configuration-inspections')
export class ConfigurationInspectionsController {
  constructor(private readonly inspections: ConfigurationInspectionsService) {}

  @Get('baselines') baselines() {
    return this.inspections.baselines();
  }

  @Roles('ADMIN', 'OPERATOR')
  @Post('baselines/:groupId')
  confirm(
    @Param('groupId', ParseUUIDPipe) groupId: string,
    @Body() input: ConfirmBaselineInput,
    @Req() req: AuthRequest,
  ) {
    return this.inspections.confirm(groupId, input, req.user.id);
  }

  @Roles('ADMIN', 'OPERATOR')
  @Patch('baselines/:groupId/schedule')
  schedule(
    @Param('groupId', ParseUUIDPipe) groupId: string,
    @Body() input: UpdateInspectionScheduleInput,
    @Req() req: AuthRequest,
  ) {
    return this.inspections.schedule(groupId, input, req.user.id);
  }

  @Roles('ADMIN', 'OPERATOR')
  @Post()
  inspect(@Body() input: InspectionInput, @Req() req: AuthRequest) {
    return this.inspections.inspect(input, req.user.id);
  }

  @Get() history(@Query() query: InspectionQuery) {
    return this.inspections.history(query);
  }

  @Get(':id/export') async download(@Param('id', ParseUUIDPipe) id: string) {
    const report = await this.inspections.report(id);
    return new StreamableFile(Buffer.from(JSON.stringify(report, null, 2)), {
      type: 'application/json; charset=utf-8',
      disposition: 'attachment; filename="configuration-' + id + '.json"',
    });
  }

  @Get(':id') report(@Param('id', ParseUUIDPipe) id: string) {
    return this.inspections.report(id);
  }
}

@Module({
  controllers: [ConfigurationInspectionsController],
  providers: [ConfigurationInspectionsService, ConfigurationSchedulerService],
})
export class ConfigurationInspectionsModule {}
