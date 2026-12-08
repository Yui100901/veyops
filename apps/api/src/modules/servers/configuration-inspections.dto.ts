import { Type } from 'class-transformer';
import {
  ArrayMaxSize,
  ArrayMinSize,
  ArrayUnique,
  Equals,
  IsArray,
  IsIn,
  IsInt,
  IsOptional,
  IsUUID,
  Max,
  Min,
  ValidateIf,
} from 'class-validator';
import { configurationFields, type ConfigurationField } from './configuration-comparison';

export class InspectionInput {
  @IsOptional() @IsUUID() groupId?: string;
  @IsOptional()
  @IsArray()
  @ArrayMinSize(2)
  @ArrayMaxSize(100)
  @ArrayUnique()
  @IsUUID('all', { each: true })
  serverIds?: string[];
  @IsOptional() @IsUUID() referenceServerId?: string;
  @IsOptional()
  @IsArray()
  @ArrayMinSize(1)
  @ArrayUnique()
  @IsIn(Object.keys(configurationFields), { each: true })
  fields?: ConfigurationField[];
}

export class ConfirmBaselineInput {
  @IsUUID() reportId!: string;
  @IsUUID() referenceServerId!: string;
  @IsArray()
  @ArrayMinSize(1)
  @ArrayUnique()
  @IsIn(Object.keys(configurationFields), { each: true })
  fields!: ConfigurationField[];
  @IsInt() @Min(0) expectedVersion!: number;
  @Equals(true) confirmed!: boolean;
  @IsOptional() @IsInt() @Min(1) @Max(10080) intervalMinutes?: number | null;
}

export class UpdateInspectionScheduleInput {
  @IsInt() @Min(1) expectedVersion!: number;
  @ValidateIf((_input, value) => value !== null)
  @IsInt()
  @Min(1)
  @Max(10080)
  expectedIntervalMinutes!: number | null;
  @ValidateIf((_input, value) => value !== null)
  @IsInt()
  @Min(1)
  @Max(10080)
  intervalMinutes!: number | null;
}

export class InspectionQuery {
  @IsOptional() @IsUUID() groupId?: string;
  @IsOptional() @Type(() => Number) @IsInt() @Min(1) @Max(1000000) page?: number;
}
