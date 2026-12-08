import {
  ArrayMaxSize,
  ArrayNotEmpty,
  IsArray,
  IsIn,
  IsInt,
  IsOptional,
  IsString,
  IsUUID,
  Matches,
  Max,
  MaxLength,
  Min,
} from 'class-validator';
import { Transform, Type } from 'class-transformer';

export class DeliveryFilters {
  @IsOptional() @IsUUID() serviceId?: string;
  @IsOptional() @IsUUID() environmentId?: string;
  @IsOptional() @Matches(/^[a-f\d]{1,64}$/i) commit?: string;
}

export class DeliveryRecordFilters extends DeliveryFilters {
  @IsOptional() @IsUUID() repositoryId?: string;
  @IsOptional() @IsUUID() projectId?: string;
  @IsOptional() @IsUUID() recordId?: string;
  @IsOptional() @IsUUID() pipelineRunId?: string;
  @IsOptional() @IsUUID() taskId?: string;
}

export class ArtifactFilters extends DeliveryRecordFilters {
  @IsOptional() @IsString() @MaxLength(200) q?: string;
  @IsOptional() @IsUUID() graphRunId?: string;
  @IsOptional() @IsUUID() artifactDefinitionId?: string;
  @IsOptional() @IsIn(['true']) unclassified?: 'true';
  @IsOptional() @IsUUID() environmentSetId?: string;
  @IsOptional() @IsUUID() serverId?: string;
  @IsOptional() @IsUUID() cursor?: string;
  @IsOptional() @Type(() => Number) @IsInt() @Min(1) @Max(200) limit?: number;
  @IsOptional() @IsString() @MaxLength(300) ref?: string;
  @IsOptional() @Matches(/^[a-f\d]{1,64}$/i) commitSha?: string;
  @IsOptional() @IsIn(['FILE', 'DIRECTORY', 'DOCKER_IMAGE']) kind?: string;
  @IsOptional()
  @IsIn(['NOT_CHECKED', 'AVAILABLE', 'MISSING', 'CHANGED', 'UNVERIFIABLE'])
  verificationStatus?: string;
}

export class ArtifactChoiceFilters extends ArtifactFilters {
  @IsUUID() declare projectId: string;
  @IsIn(['DEPLOY', 'NAMED', 'WORKSPACE']) purpose!: 'DEPLOY' | 'NAMED' | 'WORKSPACE';
}

export class ArtifactBuildFilters extends ArtifactFilters {
  @Transform(({ value }: { value: unknown }) =>
    typeof value === 'string' ? value.split(',') : value,
  )
  @IsArray()
  @ArrayNotEmpty()
  @ArrayMaxSize(100)
  @IsUUID(undefined, { each: true })
  definitions!: string[];
}
