import { Body, Controller, Get, Param, ParseUUIDPipe, Post, Req } from '@nestjs/common';
import { Roles } from '../auth/auth.decorators';
import type { AuthRequest } from '../auth/auth.guard';
import { ImageOperationDto } from './image-operation.dto';
import { ImageOperationsService } from './image-operations.service';

@Controller('images')
@Roles('ADMIN', 'OPERATOR')
export class ImageOperationsController {
  constructor(private readonly operations: ImageOperationsService) {}
  @Post('operations') create(@Body() dto: ImageOperationDto, @Req() request: AuthRequest) {
    return this.operations.create(dto, request.user.id);
  }
  @Get('exports/:taskId/:serverId') download(
    @Param('taskId', ParseUUIDPipe) taskId: string,
    @Param('serverId', ParseUUIDPipe) serverId: string,
    @Req() request: AuthRequest,
  ) {
    return this.operations.download(taskId, serverId, request.user);
  }
}
