import { BadRequestException, Controller, Get, Global, Module, Param, Query } from '@nestjs/common';
import { CommandCenterModule } from '../command-center/command-center.module';
import { RegistriesService } from '../registries/registries.service';
import { ImageInventoryService } from './image-inventory.service';
import { ImageOperationsService } from './image-operations.service';
import { ImageOperationsController } from './image-operations.controller';
import { ImageImportService } from './image-import.service';

@Controller('images')
class ImageInventoryController {
  constructor(
    private readonly inventory: ImageInventoryService,
    private readonly registries: RegistriesService,
  ) {}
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
  providers: [ImageInventoryService, ImageImportService, ImageOperationsService],
  exports: [ImageInventoryService, ImageOperationsService],
})
export class ImagesModule {}
