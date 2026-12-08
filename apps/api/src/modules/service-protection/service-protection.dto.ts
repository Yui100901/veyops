import { Type } from 'class-transformer';
import {
  IsBoolean,
  IsDefined,
  IsInt,
  IsOptional,
  IsObject,
  IsString,
  IsUUID,
  Matches,
  Max,
  MaxLength,
  Min,
  MinLength,
  ValidateNested,
} from 'class-validator';

export class PgEndpointInput {
  @IsUUID() serverId!: string;
  @IsInt() @Min(1) @Max(65535) port!: number;
  @IsString()
  @MinLength(1)
  @MaxLength(63)
  @Matches(/^[A-Za-z0-9_][A-Za-z0-9_.-]*$/)
  database!: string;
  @IsUUID() credentialId!: string;
}
class StorageInput {
  @IsUUID() serverId!: string;
  @IsString()
  @MaxLength(1024)
  @Matches(/^\/(?:[A-Za-z0-9_-][A-Za-z0-9_.-]*\/)*[A-Za-z0-9_-][A-Za-z0-9_.-]*$/)
  directory!: string;
}
class CheckInput {
  @IsString() @MaxLength(63) @Matches(/^[A-Za-z_][A-Za-z0-9_]*$/) schema!: string;
  @IsString() @MaxLength(63) @Matches(/^[A-Za-z_][A-Za-z0-9_]*$/) table!: string;
  @IsOptional() @IsString() @MaxLength(63) @Matches(/^[A-Za-z_][A-Za-z0-9_]*$/) column?: string;
  @IsOptional() @IsString() @MaxLength(256) value?: string;
}
export class ProtectionInput {
  @IsInt() @Min(0) expectedRevision!: number;
  @IsDefined() @IsObject() @ValidateNested() @Type(() => PgEndpointInput) source!: PgEndpointInput;
  @IsDefined() @IsObject() @ValidateNested() @Type(() => StorageInput) storage!: StorageInput;
  @IsOptional()
  @IsObject()
  @ValidateNested()
  @Type(() => PgEndpointInput)
  validation?: PgEndpointInput | null;
  @IsOptional() @IsObject() @ValidateNested() @Type(() => CheckInput) check?: CheckInput | null;
  @IsOptional() @IsString() @MinLength(1) @MaxLength(128) cron?: string | null;
  @IsString() @MinLength(1) @MaxLength(100) timeZone!: string;
  @IsInt() @Min(1) @Max(3650) retentionDays!: number;
}
export class PinCopy {
  @IsBoolean() pinned!: boolean;
}
export class ProtectionPage {
  @IsOptional() @Type(() => Number) @IsInt() @Min(1) @Max(1_000_000) page?: number;
}
