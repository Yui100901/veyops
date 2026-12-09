import {
  ArrayMaxSize,
  ArrayMinSize,
  ArrayUnique,
  IsArray,
  IsBoolean,
  IsIn,
  IsOptional,
  IsString,
  IsUUID,
  MaxLength,
} from 'class-validator';
import type { ConfigFileValidation } from '../servers/config-file-transport';
export class FilePreviewInput {
  @IsString() @MaxLength(4096) path!: string;
  @IsOptional() @IsUUID() groupId?: string;
  @IsOptional()
  @IsArray()
  @ArrayUnique()
  @ArrayMinSize(1)
  @ArrayMaxSize(100)
  @IsUUID('all', { each: true })
  serverIds?: string[];
  @IsOptional() @IsUUID() referenceServerId?: string;
  @IsOptional() @IsString() @MaxLength(262144) content?: string;
  @IsBoolean() sensitive!: boolean;
  @IsIn(['NONE', 'JSON', 'INI']) validation!: ConfigFileValidation;
}
export class FileTargetsInput {
  @IsArray()
  @ArrayUnique()
  @ArrayMinSize(1)
  @ArrayMaxSize(100)
  @IsUUID('all', { each: true })
  serverIds!: string[];
}
export class ConfirmFileInput extends FileTargetsInput {
  @IsArray()
  @ArrayUnique()
  @ArrayMaxSize(100)
  @IsUUID('all', { each: true })
  createServerIds!: string[];
}
export class RestoreFileInput {
  @IsUUID() serverId!: string;
}
