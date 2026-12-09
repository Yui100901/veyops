import {
  Body,
  Controller,
  Get,
  Param,
  ParseUUIDPipe,
  PayloadTooLargeException,
  Post,
  Req,
  UnsupportedMediaTypeException,
} from '@nestjs/common';
import { Roles } from '../auth/auth.decorators';
import type { AuthRequest } from '../auth/auth.guard';
import { ImageOperationDto } from './image-operation.dto';
import { ImageOperationsService } from './image-operations.service';
import { ImageImportService } from './image-import.service';
import { IMAGE_IMPORT_MAX_BYTES } from './offline-image-archive';

@Controller('images')
@Roles('ADMIN', 'OPERATOR')
export class ImageOperationsController {
  constructor(
    private readonly operations: ImageOperationsService,
    private readonly imports: ImageImportService,
  ) {}
  @Post('servers/:serverId/imports/preview') preview(
    @Param('serverId', ParseUUIDPipe) serverId: string,
    @Req() request: AuthRequest,
  ) {
    if (
      !request.is('application/octet-stream') ||
      (request.headers['content-encoding'] ?? 'identity') !== 'identity'
    )
      throw new UnsupportedMediaTypeException('请以二进制文件上传 Docker 镜像归档。');
    if (Number(request.headers['content-length']) > IMAGE_IMPORT_MAX_BYTES)
      throw new PayloadTooLargeException('镜像归档超过上传大小上限。');
    return this.imports.preview(request, serverId, request.user.id);
  }
  @Post('servers/:serverId/imports/:uploadId/confirm') confirm(
    @Param('serverId', ParseUUIDPipe) serverId: string,
    @Param('uploadId', ParseUUIDPipe) uploadId: string,
    @Req() request: AuthRequest,
  ) {
    return this.imports.confirm(uploadId, serverId, request.user.id);
  }
  @Post('operations/delete-preview') previewDeletion(@Body() dto: ImageOperationDto) {
    return this.operations.previewDeletion(dto);
  }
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
