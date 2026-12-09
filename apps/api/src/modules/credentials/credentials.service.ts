import { CredentialUsage } from './credential-usage';
import { CredentialChecks, type CheckKind } from './credential-checks';
import {
  BadRequestException,
  ConflictException,
  Controller,
  Delete,
  Get,
  Global,
  Injectable,
  Module,
  NotFoundException,
  Param,
  Post,
  Patch,
  Body,
  Req,
  Query,
  ParseUUIDPipe,
} from '@nestjs/common';
import { createCipheriv, createDecipheriv, randomBytes, randomUUID } from 'node:crypto';
import {
  IsUUID,
  IsIn,
  IsObject,
  IsOptional,
  IsString,
  MaxLength,
  MinLength,
} from 'class-validator';
import type { Transaction } from 'kysely';
import { DatabaseService } from '../../core/database/database.service';
import type { Database } from '../../core/database/schema';
import { encryptionKey } from '../../core/config';
import { Roles } from '../auth/auth.decorators';
import type { AuthRequest } from '../auth/auth.guard';
import { AuditService } from '../audit/audit.service';
import { pipelineNodeSecrets } from '../pipelines/pipeline-node-config';
import type { PipelineDefinition } from '../pipelines/pipeline.types';
import { lockProjectGraph } from '../projects/project-guards';
import {
  assertProjectResourceRemovable,
  ResourceReferenceConflict,
} from '../projects/project-resource-protection';

export const variableCredentialType = 'ENVIRONMENT_VARIABLE';

export function variableCredentialValue(secret: Record<string, string>) {
  return secret.value ?? secret.secret ?? secret.password ?? secret.apiKey ?? secret.token;
}

const credentialTypes = [
  'SSH_PASSWORD',
  'SSH_KEY',
  'GIT_TOKEN',
  'GIT_PASSWORD',
  'API_KEY',
  'API_SECRET',
  'DOCKER_REGISTRY',
  'USERNAME_PASSWORD',
  'CUSTOM_SECRET',
];
class CredentialDto {
  @IsString() @MinLength(1) @MaxLength(100) name!: string;
  @IsIn(credentialTypes) type!: string;
  @IsObject() secret!: Record<string, string>;
  @IsOptional() @IsObject() metadata?: Record<string, string>;
}
class UpdateCredentialDto {
  @IsOptional() @IsString() @MinLength(1) @MaxLength(100) name?: string;
  @IsOptional() @IsObject() secret?: Record<string, string>;
  @IsOptional() @IsIn(['ACTIVE', 'DISABLED']) status?: string;
}

@Injectable()
export class CredentialsService {
  private readonly key = encryptionKey();
  constructor(
    private readonly database: DatabaseService,
    private readonly audit: AuditService,
  ) {}
  private encrypt(secret: Record<string, string>) {
    const nonce = randomBytes(12);
    const cipher = createCipheriv('aes-256-gcm', this.key, nonce);
    const ciphertext = Buffer.concat([
      cipher.update(JSON.stringify(secret), 'utf8'),
      cipher.final(),
    ]);
    return {
      ciphertext: ciphertext.toString('base64'),
      nonce: nonce.toString('base64'),
      auth_tag: cipher.getAuthTag().toString('base64'),
      key_version: 'v1',
    };
  }
  private validateSecret(type: string, secret: Record<string, string>) {
    const keys = Object.keys(secret);
    if (
      !keys.length ||
      keys.length > 10 ||
      Object.values(secret).some((v) => typeof v !== 'string' || v.length > 100_000)
    )
      throw new BadRequestException('凭据内容无效');
    const required = (
      {
        SSH_PASSWORD: 'password',
        SSH_KEY: 'privateKey',
        GIT_TOKEN: 'token',
        API_KEY: 'apiKey',
      } as Record<string, string>
    )[type];
    if (required && !secret[required]) throw new BadRequestException(`凭据缺少 ${required}`);
  }
  async list(db = this.database.db) {
    const rows = await db
      .selectFrom('credentials')
      .select(['id', 'name', 'type', 'status', 'created_at', 'updated_at'])
      .where('type', '!=', variableCredentialType)
      .orderBy('created_at', 'desc')
      .execute();
    return rows.map((r) => ({
      id: r.id,
      name: r.name,
      type: r.type,
      status: r.status,
      createdAt: r.created_at,
      updatedAt: r.updated_at,
    }));
  }
  async create(dto: CredentialDto, userId: string, transaction?: Transaction<Database>) {
    this.validateSecret(dto.type, dto.secret);
    if (
      dto.metadata &&
      (Object.values(dto.metadata).some((v) => typeof v !== 'string') ||
        Object.keys(dto.metadata).some((k) => /password|secret|token|key/i.test(k)))
    )
      throw new BadRequestException('元数据不能保存敏感值');
    const id = randomUUID();
    const now = Date.now();
    // Metadata is deliberately restricted to a description to prevent accidental secret disclosure.
    const metadata = { description: dto.metadata?.description || '' };
    const db = transaction ?? this.database.db;
    await db
      .insertInto('credentials')
      .values({
        id,
        name: dto.name,
        type: dto.type,
        ...this.encrypt(dto.secret),
        metadata_json: JSON.stringify(metadata),
        status: 'ACTIVE',
        created_by: userId,
        created_at: now,
        updated_at: now,
      })
      .execute();
    await this.audit.record(userId, 'credential.create', 'credential', id, {}, transaction);
    return (await this.list(db)).find((c) => c.id === id)!;
  }
  async storeWebhookSecret(
    tx: Transaction<Database>,
    userId: string,
    name: string,
    secret: string,
    managedId?: string,
  ) {
    const encrypted = this.encrypt({ value: secret });
    const now = Date.now();
    const existing = managedId
      ? await tx
          .updateTable('credentials')
          .set({ ...encrypted, updated_at: now })
          .where('id', '=', managedId)
          .where('type', '=', 'CUSTOM_SECRET')
          .where('status', '=', 'ACTIVE')
          .returning('id')
          .executeTakeFirst()
      : undefined;
    const id = existing?.id ?? randomUUID();
    if (!existing)
      await tx
        .insertInto('credentials')
        .values({
          id,
          name,
          type: 'CUSTOM_SECRET',
          ...encrypted,
          status: 'ACTIVE',
          created_by: userId,
          created_at: now,
          updated_at: now,
        })
        .execute();
    return { id, nonce: encrypted.nonce };
  }

  async storeVariableValue(
    tx: Transaction<Database>,
    userId: string,
    variable: string,
    value: string,
  ) {
    const id = randomUUID();
    const now = Date.now();
    await tx
      .insertInto('credentials')
      .values({
        id,
        name: variable,
        type: variableCredentialType,
        ...this.encrypt({ value }),
        status: 'ACTIVE',
        created_by: userId,
        created_at: now,
        updated_at: now,
      })
      .execute();
    return id;
  }
  async decrypt(
    id: string,
    expectedNonce?: string,
    db = this.database.db,
  ): Promise<Record<string, string>> {
    let query = db.selectFrom('credentials').selectAll().where('id', '=', id);
    if (expectedNonce) query = query.where('nonce', '=', expectedNonce);
    const row = await query.executeTakeFirst();
    if (!row || row.status !== 'ACTIVE') throw new BadRequestException('凭据不存在或已禁用');
    const decipher = createDecipheriv('aes-256-gcm', this.key, Buffer.from(row.nonce, 'base64'));
    decipher.setAuthTag(Buffer.from(row.auth_tag, 'base64'));
    return JSON.parse(
      Buffer.concat([
        decipher.update(Buffer.from(row.ciphertext, 'base64')),
        decipher.final(),
      ]).toString('utf8'),
    ) as Record<string, string>;
  }
  async assertSsh(id: string) {
    const row = await this.database.db
      .selectFrom('credentials')
      .select(['type', 'status'])
      .where('id', '=', id)
      .executeTakeFirst();
    if (!row || row.status !== 'ACTIVE' || !['SSH_PASSWORD', 'SSH_KEY'].includes(row.type))
      throw new BadRequestException('请选择启用的 SSH 凭据');
  }
  async update(id: string, dto: UpdateCredentialDto, userId: string) {
    const row = await this.database.db
      .selectFrom('credentials')
      .select(['id', 'type'])
      .where('id', '=', id)
      .where('type', '!=', variableCredentialType)
      .executeTakeFirst();
    if (!row) throw new NotFoundException('凭据不存在');
    if (dto.secret) this.validateSecret(row.type, dto.secret);
    await this.database.db.transaction().execute(async (tx) => {
      await lockProjectGraph(tx);
      await tx
        .updateTable('credentials')
        .set({
          name: dto.name,
          status: dto.status,
          ...(dto.secret ? this.encrypt(dto.secret) : {}),
          updated_at: Date.now(),
        })
        .where('id', '=', id)
        .execute();
      if (row.type === 'GIT_TOKEN' && (dto.secret || dto.status !== undefined)) {
        await tx
          .updateTable('git_sources')
          .set({ state: 'NEW', sync_id: null, cache_nonce: null })
          .where('credential_id', '=', id)
          .execute();
      }
      if (
        (dto.secret || dto.status !== undefined) &&
        ['DOCKER_REGISTRY', 'USERNAME_PASSWORD'].includes(row.type)
      ) {
        const registryIds = tx
          .selectFrom('registries')
          .select('id')
          .where('credential_id', '=', id);
        await tx
          .updateTable('registries')
          .set((eb) => ({ cache_revision: eb('cache_revision', '+', 1) }))
          .where('credential_id', '=', id)
          .execute();
        await tx
          .deleteFrom('registry_repositories')
          .where('registry_id', 'in', registryIds)
          .execute();
      }
      await this.audit.record(userId, 'credential.update', 'credential', id, {}, tx);
    });
    return (await this.list()).find((c) => c.id === id)!;
  }
  async remove(id: string, userId: string) {
    const row = await this.database.db
      .selectFrom('credentials')
      .select('id')
      .where('id', '=', id)
      .where('type', '!=', variableCredentialType)
      .executeTakeFirst();
    if (!row) throw new NotFoundException('凭据不存在');
    try {
      await this.database.db.transaction().execute(async (tx) => {
        await lockProjectGraph(tx);
        await assertProjectResourceRemovable(tx, { resourceType: 'CREDENTIAL', resourceId: id });
        await tx
          .updateTable('credentials')
          .set((eb) => ({ updated_at: eb.ref('updated_at') }))
          .where('id', '=', id)
          .execute();
        const versions = await tx
          .selectFrom('pipeline_versions')
          .select('definition_json')
          .where('definition_json', 'like', `%${id}%`)
          .execute();
        if (
          versions.some(({ definition_json }) =>
            pipelineNodeSecrets(JSON.parse(definition_json) as PipelineDefinition).includes(id),
          )
        )
          throw new ConflictException('凭据被流水线环境节点引用');
        await tx.deleteFrom('credentials').where('id', '=', id).execute();
      });
    } catch (error) {
      if (error instanceof ResourceReferenceConflict) throw error;
      throw new ConflictException('凭据正在被资源或历史任务引用，不能删除；可以禁用');
    }
    await this.audit.record(userId, 'credential.delete', 'credential', id);
    return { success: true };
  }
}
class CheckInput {
  @IsIn(['server', 'repo', 'registry']) kind!: CheckKind;
  @IsUUID() target!: string;
}
@Controller('credentials')
class CredentialsController {
  constructor(
    private readonly service: CredentialsService,
    private readonly usage: CredentialUsage,
    private readonly checks: CredentialChecks,
  ) {}
  @Get('usage-summary') async counts(@Req() req: AuthRequest) {
    return (await this.usage.read(req.user.role)).summary;
  }
  @Get(':id/usage') async references(
    @Param('id', ParseUUIDPipe) id: string,
    @Req() req: AuthRequest,
    @Query('page') page?: string,
    @Query('history') history?: string,
  ) {
    const { items, total } = await this.usage.read(
      req.user.role,
      id,
      history === 'true',
      Number(page ?? 1),
    );
    const checks =
      req.user.role === 'ADMIN'
        ? await this.checks.recent(
            id,
            items.filter((row) => row.canVerify).map((row) => row.key),
          )
        : {};
    return { items, total, checks };
  }
  @Post(':id/usage/check') @Roles('ADMIN') check(
    @Param('id', ParseUUIDPipe) id: string,
    @Body() input: CheckInput,
    @Req() req: AuthRequest,
  ) {
    return this.checks.verify(id, input.kind, input.target, req.user.id);
  }
  @Get() list() {
    return this.service.list();
  }
  @Roles('ADMIN') @Post() create(@Body() dto: CredentialDto, @Req() req: AuthRequest) {
    return this.service.create(dto, req.user.id);
  }
  @Roles('ADMIN') @Patch(':id') update(
    @Param('id') id: string,
    @Body() dto: UpdateCredentialDto,
    @Req() req: AuthRequest,
  ) {
    return this.service.update(id, dto, req.user.id);
  }
  @Roles('ADMIN') @Delete(':id') remove(@Param('id') id: string, @Req() req: AuthRequest) {
    return this.service.remove(id, req.user.id);
  }
}
@Global()
@Module({
  controllers: [CredentialsController],
  providers: [CredentialsService, CredentialUsage, CredentialChecks],
  exports: [CredentialsService],
})
export class CredentialsModule {}
