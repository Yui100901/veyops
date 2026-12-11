import {
  BadRequestException,
  Body,
  ConflictException,
  Controller,
  Get,
  HttpException,
  Module,
  Param,
  ParseUUIDPipe,
  Post,
  Query,
  Req,
} from '@nestjs/common';
import {
  ArrayMaxSize,
  ArrayMinSize,
  ArrayUnique,
  IsArray,
  IsBoolean,
  IsObject,
  IsOptional,
  IsString,
  IsUUID,
  Matches,
  MaxLength,
  MinLength,
} from 'class-validator';
import { Roles } from '../auth/auth.decorators';
import type { AuthRequest } from '../auth/auth.guard';
import { objectName, safePath } from '../../infrastructure/docker/app-transfer/types';
import { AppTransfers, reason } from './transfers.service';
import { AppPackages } from './transfer-store';
class BackupInput {
  @IsString() @MinLength(1) @MaxLength(100) name!: string;
  @IsArray()
  @ArrayMinSize(1)
  @ArrayMaxSize(20)
  @ArrayUnique()
  @Matches(/^[a-f0-9]{64}$/, { each: true })
  ids!: string[];
  @IsArray()
  @ArrayMaxSize(64)
  @ArrayUnique()
  @Matches(objectName, { each: true })
  volumes!: string[];
  @IsBoolean() offline!: boolean;
  @IsBoolean() quiesced!: boolean;
}
class RestoreInput {
  @IsUUID() packageId!: string;
  @IsString() @Matches(/^(?:[a-zA-Z0-9][\w.-]{0,30})?$/) prefix!: string;
  @IsBoolean() start!: boolean;
  @IsBoolean() empty!: boolean;
  @IsOptional() @IsObject() portMap?: Record<string, { ip: string; host: string }>;
  @IsOptional() @IsObject() networkMap?: Record<string, string>;
  @IsObject() volumeMap!: Record<string, string>;
  @IsObject() bindMap!: Record<string, string>;
}
class Key {
  @Matches(/^[a-f0-9]{64}$/) key!: string;
}
async function explain<T>(work: Promise<T>) {
  try {
    return await work;
  } catch (e) {
    if (e instanceof HttpException) throw e;
    throw new ConflictException(reason(e));
  }
}
@Controller('app-transfers')
@Roles('ADMIN', 'OPERATOR')
class TransferController {
  constructor(
    private readonly service: AppTransfers,
    private readonly packages: AppPackages,
  ) {}
  @Get('packages') list() {
    return this.packages.list();
  }
  @Get('packages/:id') detail(@Param('id', ParseUUIDPipe) id: string) {
    return this.packages.details(id);
  }
  @Get('packages/:id/compose') compose(@Param('id', ParseUUIDPipe) id: string) {
    return explain(this.packages.compose(id));
  }
  @Get('tasks') tasks(@Query('taskId') taskId?: string) {
    return this.service.recent(taskId);
  }
  @Get('tasks/:id/items') items(@Param('id', ParseUUIDPipe) id: string) {
    return this.service.items(id);
  }
  @Get('servers/:id/containers') containers(@Param('id', ParseUUIDPipe) id: string) {
    return explain(this.service.containers(id));
  }
  @Post('servers/:id/backup-preview') backup(
    @Param('id', ParseUUIDPipe) id: string,
    @Body() body: BackupInput,
    @Req() r: AuthRequest,
  ) {
    const { name, ...options } = body;
    return explain(this.service.make(id, r.user.id, { kind: 'BACKUP', name, options }));
  }
  @Post('servers/:id/restore-preview') restore(
    @Param('id', ParseUUIDPipe) id: string,
    @Body() body: RestoreInput,
    @Req() r: AuthRequest,
  ) {
    const { packageId, ...options } = body;
    for (const [map, valid] of [
      [options.networkMap ?? {}, (p: string) => objectName.test(p)],
      [options.volumeMap, (p: string) => objectName.test(p)],
      [options.bindMap, safePath],
    ] as const) {
      if (
        Object.keys(map).length > 64 ||
        Object.entries(map).some(([k, v]) => typeof v !== 'string' || !valid(k) || !valid(v))
      )
        throw new BadRequestException('资源映射无效');
    }
    return explain(this.service.make(id, r.user.id, { kind: 'RESTORE', packageId, options }));
  }
  @Post('plans/:id/confirm') confirm(
    @Param('id', ParseUUIDPipe) id: string,
    @Req() r: AuthRequest,
  ) {
    return this.service.confirm(id, r.user.id);
  }
  @Post('tasks/:id/retry-preview') retryPreview(
    @Param('id', ParseUUIDPipe) id: string,
    @Req() r: AuthRequest,
  ) {
    return explain(this.service.retryPreview(id, r.user.id));
  }
  @Post('tasks/:id/cleanup') cleanup(
    @Param('id', ParseUUIDPipe) id: string,
    @Req() r: AuthRequest,
  ) {
    return explain(this.service.recover(id, r.user.id));
  }
  @Post('packages/:id/export') @Roles('ADMIN') download(
    @Param('id', ParseUUIDPipe) id: string,
    @Body() body: Key,
    @Req() r: AuthRequest,
  ) {
    return explain(this.packages.ticket(id, body.key, r.user.id));
  }
  @Get('packages/:id/download/:ticket') @Roles('ADMIN') redeem(
    @Param('id', ParseUUIDPipe) id: string,
    @Param('ticket', ParseUUIDPipe) ticket: string,
    @Req() r: AuthRequest,
  ) {
    return explain(this.packages.redeem(id, ticket, r.user.id));
  }
  @Post('packages/media-import') @Roles('ADMIN') importDM(@Req() r: AuthRequest) {
    if (
      !r.is('multipart/form-data') ||
      (r.headers['content-encoding'] ?? 'identity') !== 'identity'
    )
      throw new BadRequestException('请上传 dm 归档或全部分卷');
    return explain(this.packages.importDM(r, String(r.headers['content-type']), r.user.id));
  }
  @Post('packages/import') @Roles('ADMIN') upload(@Req() r: AuthRequest) {
    if (
      !r.is('application/octet-stream') ||
      (r.headers['content-encoding'] ?? 'identity') !== 'identity'
    )
      throw new BadRequestException('请上传应用备份包');
    return explain(
      this.packages.import(r, String(r.headers['x-veyops-recovery-key'] ?? ''), r.user.id),
    );
  }
}
@Module({ controllers: [TransferController], providers: [AppPackages, AppTransfers] })
export class AppTransfersModule {}
