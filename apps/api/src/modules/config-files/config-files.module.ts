import { Body, Controller, Get, Module, Param, ParseUUIDPipe, Post, Req } from '@nestjs/common';
import { Roles } from '../auth/auth.decorators';
import type { AuthRequest } from '../auth/auth.guard';
import { ConfigFilesService } from './config-files.service';
import { ConfigFileTransport } from '../servers/config-file-transport';
import {
  FilePreviewInput,
  FileTargetsInput,
  ConfirmFileInput,
  RestoreFileInput,
} from './config-files.dto';

@Controller('config-files')
class ConfigFilesController {
  constructor(private readonly files: ConfigFilesService) {}
  @Post('previews')
  @Roles('ADMIN', 'OPERATOR')
  preview(@Body() input: FilePreviewInput, @Req() req: AuthRequest) {
    return this.files.preview(input, req.user);
  }
  @Post('previews/:id/confirm')
  @Roles('ADMIN', 'OPERATOR')
  confirm(
    @Param('id', ParseUUIDPipe) id: string,
    @Body() input: ConfirmFileInput,
    @Req() req: AuthRequest,
  ) {
    return this.files.confirm(id, input, req.user);
  }
  @Get('tasks/:id')
  task(@Param('id', ParseUUIDPipe) id: string, @Req() req: AuthRequest) {
    return this.files.detail(id, req.user);
  }
  @Post('tasks/:id/retry-preview')
  @Roles('ADMIN', 'OPERATOR')
  retry(
    @Param('id', ParseUUIDPipe) id: string,
    @Body() input: FileTargetsInput,
    @Req() req: AuthRequest,
  ) {
    return this.files.retry(id, input.serverIds, req.user);
  }
  @Post('tasks/:id/restore')
  @Roles('ADMIN', 'OPERATOR')
  restore(
    @Param('id', ParseUUIDPipe) id: string,
    @Body() input: RestoreFileInput,
    @Req() req: AuthRequest,
  ) {
    return this.files.restore(id, input.serverId, req.user);
  }
}
@Module({
  controllers: [ConfigFilesController],
  providers: [ConfigFilesService, ConfigFileTransport],
})
export class ConfigFilesModule {}
