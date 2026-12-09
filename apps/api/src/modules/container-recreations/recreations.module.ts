import { Body, Controller, Get, Module, Param, ParseUUIDPipe, Post, Req } from '@nestjs/common';
import { IsOptional, IsString, Matches, MaxLength } from 'class-validator';
import { DockerManagementModule } from '../../infrastructure/docker/docker-management.module';
import { Roles } from '../auth/auth.decorators';
import type { AuthRequest } from '../auth/auth.guard';
import { ContainerRecreations } from './recreations.service';
class Preview {
  @Matches(/^[a-f0-9]{64}$/) containerId!: string;
  @IsOptional() @IsString() @MaxLength(512) image?: string;
}
@Roles('ADMIN', 'OPERATOR')
@Controller('servers/:serverId/container-recreations')
class RecreationController {
  constructor(private readonly operations: ContainerRecreations) {}
  @Get() list(@Param('serverId', ParseUUIDPipe) server: string) {
    return this.operations.recent(server);
  }
  @Post('preview') preview(
    @Param('serverId', ParseUUIDPipe) server: string,
    @Body() input: Preview,
    @Req() req: AuthRequest,
  ) {
    return this.operations.preview(server, input.containerId, input.image, req.user.id);
  }
  @Post(':id/execute') execute(
    @Param('serverId', ParseUUIDPipe) server: string,
    @Param('id', ParseUUIDPipe) id: string,
    @Req() req: AuthRequest,
  ) {
    return this.operations.execute(server, id, req.user.id);
  }
  @Post(':id/recover') recover(
    @Param('serverId', ParseUUIDPipe) server: string,
    @Param('id', ParseUUIDPipe) id: string,
    @Req() req: AuthRequest,
  ) {
    return this.operations.recover(server, id, req.user.id);
  }
}
@Module({
  imports: [DockerManagementModule],
  controllers: [RecreationController],
  providers: [ContainerRecreations],
})
export class ContainerRecreationsModule {}
