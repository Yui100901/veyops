import {
  ArrayMaxSize,
  IsArray,
  IsUUID,
  IsBoolean,
  IsIn,
  IsInt,
  IsOptional,
  IsString,
  Length,
  Matches,
  Max,
  Min,
  ValidateIf,
  Equals,
} from 'class-validator';
import { maxOperationParallelTargets } from '../system/system-settings.service';

export class TargetSelectionDto {
  @IsOptional() @IsUUID() savedTargetId?: string;
  @IsOptional() @IsArray() @ArrayMaxSize(100) @IsString({ each: true }) serverIds?: string[];
  @IsOptional() @IsArray() @ArrayMaxSize(100) @IsString({ each: true }) groupIds?: string[];
  @IsOptional()
  @IsArray()
  @ArrayMaxSize(100)
  @IsString({ each: true })
  deploymentTargetIds?: string[];
  @IsOptional() @IsArray() @ArrayMaxSize(100) @IsString({ each: true }) projectIds?: string[];
  @IsOptional() @IsArray() @ArrayMaxSize(100) @IsString({ each: true }) environmentIds?: string[];
  @IsOptional() @IsArray() @ArrayMaxSize(30) @IsString({ each: true }) tags?: string[];
}
export class ExecutionOptionsDto extends TargetSelectionDto {
  @IsBoolean() @Equals(true, { message: '必须确认目标及命令后才能执行' }) confirmed!: boolean;
  @IsOptional() @IsString() @Matches(/^[a-f0-9]{64}$/) expectedTargetHash?: string;
  @IsOptional() @IsIn(['PARALLEL', 'SEQUENTIAL']) strategy: 'PARALLEL' | 'SEQUENTIAL' = 'PARALLEL';
  @ValidateIf((_object, value) => value !== undefined)
  @IsInt()
  @Min(1)
  @Max(maxOperationParallelTargets)
  maxParallel?: number;
  @IsOptional() @IsIn(['STOP', 'CONTINUE']) failurePolicy?: 'STOP' | 'CONTINUE';
  @IsOptional() @IsInt() @Min(1) @Max(3600) timeout?: number;
}
export class CommandPreviewDto extends TargetSelectionDto {
  @IsOptional() @IsUUID() sourceTaskId?: string;
}
export class ExecuteCommandDto extends ExecutionOptionsDto {
  @IsOptional() @IsUUID() sourceTaskId?: string;
  @IsOptional() @IsString() @Matches(/^[a-zA-Z0-9_-]{16,100}$/) confirmationId?: string;
  @IsOptional() @IsString() @Length(1, 120) name?: string;
  @IsString() @Length(1, 65536) command!: string;
  @IsOptional() @IsBoolean() interactive?: boolean;
}

export class InteractiveCommandInputDto {
  @Matches(/^[A-Za-z0-9_-]{8,96}$/) requestId!: string;
  @IsString() @Length(1, 4096) input!: string;
  @IsOptional() @IsArray() @ArrayMaxSize(100) @IsString({ each: true }) targetIds?: string[];
}
