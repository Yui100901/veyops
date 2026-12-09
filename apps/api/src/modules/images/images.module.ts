import { FleetProtection } from '../docker-fleet/protection';
import { ImageTargetReview } from './image-target-review';
import { ArrayMaxSize, ArrayNotEmpty, ArrayUnique, IsArray, IsUUID } from 'class-validator';
import { DockerResourceReports } from './docker-resource-report';
import {
  Body,
  Post,
  BadRequestException,
  Controller,
  Get,
  Global,
  Module,
  Param,
  Query,
} from '@nestjs/common';
import { CommandCenterModule } from '../command-center/command-center.module';
import { RegistriesService } from '../registries/registries.service';
import { ImageInventoryService } from './image-inventory.service';
import { ImageOperationsService } from './image-operations.service';
import { ImageOperationsController } from './image-operations.controller';
import { ImageImportService } from './image-import.service';

class ReportTargets {
  @IsArray()
  @ArrayNotEmpty()
  @ArrayMaxSize(20)
  @ArrayUnique()
  @IsUUID('all', { each: true })
  serverIds!: string[];
}
@Controller('images')
class ImageInventoryController {
  constructor(
    private readonly inventory: ImageInventoryService,
    private readonly registries: RegistriesService,
    private readonly reports: DockerResourceReports,
  ) {}
  @Post('diagnostics') diagnostic(@Body() input: ReportTargets) {
    return this.reports.collect(input.serverIds);
  }
  @Get('servers/:id') list(@Param('id') id: string) {
    return this.inventory.refresh(id);
  }
  @Get('servers/:id/images/:imageId') detail(
    @Param('id') id: string,
    @Param('imageId') imageId: string,
  ) {
    return this.inventory.detail(id, imageId);
  }
  @Get('registries/:id') repositories(@Param('id') id: string, @Query('after') cursor?: string) {
    return this.registries.imagePage(id, undefined, cursor);
  }
  @Get('registries/:id/tags') tags(
    @Param('id') id: string,
    @Query('repository') name: string,
    @Query('after') cursor?: string,
  ) {
    if (!name) throw new BadRequestException('需要镜像库路径');
    return this.registries.imagePage(id, name, cursor);
  }
}

@Global()
@Module({
  imports: [CommandCenterModule],
  controllers: [ImageInventoryController, ImageOperationsController],
  providers: [
    FleetProtection,
    ImageTargetReview,
    DockerResourceReports,
    ImageInventoryService,
    ImageImportService,
    ImageOperationsService,
  ],
  exports: [FleetProtection, DockerResourceReports, ImageInventoryService, ImageOperationsService],
})
export class ImagesModule {}
