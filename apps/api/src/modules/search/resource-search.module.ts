import { Controller, Get, Module, Query } from '@nestjs/common';
import { IsIn, IsOptional, IsString, Matches, MaxLength } from 'class-validator';
import { ResourceSearchService, resourceKinds, type ResourceKind } from './resource-search.service';

class SearchQuery {
  @IsOptional() @IsString() @MaxLength(160) @Matches(/^[^\u0000]*$/) q?: string;
  @IsOptional() @IsIn(resourceKinds) kind?: ResourceKind;
}

@Controller('search')
class ResourceSearchController {
  constructor(private readonly resources: ResourceSearchService) {}

  @Get()
  search(@Query() query: SearchQuery) {
    return this.resources.search(query.q?.trim() ?? '', query.kind);
  }
}

@Module({ controllers: [ResourceSearchController], providers: [ResourceSearchService] })
export class ResourceSearchModule {}
