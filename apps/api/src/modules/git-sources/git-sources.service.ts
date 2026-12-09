import {
  BadRequestException,
  Body,
  ConflictException,
  Controller,
  Get,
  Injectable,
  Module,
  NotFoundException,
  Param,
  ParseUUIDPipe,
  Patch,
  Post,
  Req,
} from '@nestjs/common';
import { IsBoolean, IsIn, IsOptional, IsString, IsUUID, MaxLength } from 'class-validator';
import { randomUUID } from 'node:crypto';
import { sourceRows, sourceState } from './catalog-access';
import type { GitProvider } from '../../core/database/git-sources';
import { DatabaseService } from '../../core/database/database.service';
import { AuditService } from '../audit/audit.service';
import { Roles, type Role } from '../auth/auth.decorators';
import type { AuthRequest } from '../auth/auth.guard';
import { CredentialsService } from '../credentials/credentials.service';
import { lockProjectGraph } from '../projects/project-guards';
import { httpCloneUrl } from '../projects/http-clone-url';
import { discover, SourceSyncError } from './provider';

class SourceSettings {
  @IsString() @MaxLength(100) name!: string;
  @IsIn(['GITHUB', 'GITLAB', 'GITEA']) provider!: GitProvider;
  @IsString() @MaxLength(2048) instance!: string;
  @IsString() @MaxLength(255) account!: string;
  @IsOptional() @IsUUID() credentialId?: string | null;
  @IsBoolean() sharePrivate!: boolean;
  @IsBoolean() enabled!: boolean;
}
@Injectable()
export class GitSources {
  constructor(
    private readonly database: DatabaseService,
    private readonly credentials: CredentialsService,
    private readonly audit: AuditService,
  ) {}
  async list(role: Role) {
    const rows = await sourceRows(this.database.db).orderBy('s.name').orderBy('s.id').execute();
    return rows
      .filter((s) => role === 'ADMIN' || s.enabled)
      .map((s) => ({
        id: s.id,
        name: s.name,
        provider: s.provider,
        instance: s.instance,
        account: s.account,
        state: sourceState(s),
        lastSuccess: s.last_success,
        ...(role === 'ADMIN' && {
          credentialId: s.credential_id,
          enabled: !!s.enabled,
          sharePrivate: !!s.share_private,
        }),
      }));
  }
  async save(id: string | null, dto: SourceSettings, user: string) {
    const instance = httpCloneUrl(dto.instance.trim()).replace(/\/+$/, '');
    const account = dto.account.trim();
    if (
      !dto.name.trim() ||
      (account && !/^[a-zA-Z0-9_][a-zA-Z0-9_.-]*$/.test(account)) ||
      (!dto.credentialId && !account)
    )
      throw new BadRequestException('请填写名称和有效的账号；当前认证账号需要 API 凭据');
    const sourceId = id ?? randomUUID();
    await this.database.db.transaction().execute(async (tx) => {
      await lockProjectGraph(tx);
      if (
        dto.credentialId &&
        !(await tx
          .selectFrom('credentials')
          .select('id')
          .where('id', '=', dto.credentialId)
          .where('type', '=', 'GIT_TOKEN')
          .$if(dto.enabled, (q) => q.where('status', '=', 'ACTIVE'))
          .executeTakeFirst())
      )
        throw new BadRequestException('请选择有效的只读 Git Token');
      const config = {
        name: dto.name.trim(),
        provider: dto.provider,
        instance,
        account,
        credential_id: dto.credentialId ?? null,
        share_private: Number(dto.sharePrivate),
        enabled: Number(dto.enabled),
      };
      if (id) {
        const old = await tx
          .selectFrom('git_sources')
          .selectAll()
          .where('id', '=', id)
          .executeTakeFirst();
        if (!old) throw new NotFoundException('Git 来源不存在');
        if (old.instance !== instance || old.provider !== dto.provider)
          throw new BadRequestException('更换实例请新建 Git 来源');
        const invalidate =
          old.account !== account ||
          old.credential_id !== config.credential_id ||
          old.enabled !== config.enabled;
        await tx
          .updateTable('git_sources')
          .set({
            ...config,
            ...(invalidate && {
              state: 'NEW',
              sync_id: null,
              started_at: null,
              cache_nonce: null,
              last_success: null,
            }),
          })
          .where('id', '=', id)
          .execute();
      } else
        await tx
          .insertInto('git_sources')
          .values({
            ...config,
            id: sourceId,
            state: 'NEW',
            sync_id: null,
            started_at: null,
            cache_nonce: null,
            last_success: null,
          })
          .execute();
      await this.audit.record(
        user,
        id ? 'git.source.update' : 'git.source.create',
        'gitSource',
        sourceId,
        {},
        tx,
      );
    });
    return { id: sourceId };
  }
  async refresh(id: string, user: string) {
    const db = this.database.db,
      ticket = randomUUID(),
      now = Date.now();
    const source = await db.transaction().execute(async (tx) => {
      const claim = await tx
        .updateTable('git_sources')
        .set({ state: 'SYNCING', sync_id: ticket, started_at: now })
        .where('id', '=', id)
        .where('enabled', '=', 1)
        .where((eb) => eb.or([eb('sync_id', 'is', null), eb('started_at', '<', now - 150000)]))
        .returning('id')
        .executeTakeFirst();
      if (!claim) throw new ConflictException('来源不存在、已停用或正在同步');
      return sourceRows(tx).where('s.id', '=', id).executeTakeFirstOrThrow();
    });
    try {
      let token: string | undefined;
      if (source.credential_id) {
        if (!source.nonce || source.credentialStatus !== 'ACTIVE') throw new SourceSyncError(true);
        token = (await this.credentials.decrypt(source.credential_id, source.nonce)).token;
        if (!token) throw new SourceSyncError(true);
      }
      const summaries = await discover(source, token);
      await db.transaction().execute(async (tx) => {
        await lockProjectGraph(tx);
        const updated = await tx
          .updateTable('git_sources')
          .set({
            state: 'READY',
            sync_id: null,
            cache_nonce: source.nonce,
            last_success: Date.now(),
          })
          .where('id', '=', id)
          .where('sync_id', '=', ticket)
          .where('enabled', '=', 1)
          .returning('id')
          .executeTakeFirst();
        if (!updated) throw new ConflictException('来源配置已变化，请重新同步');
        const current = await sourceRows(tx).where('s.id', '=', id).executeTakeFirstOrThrow();
        if (current.nonce !== source.nonce || sourceState(current) !== 'READY')
          throw new SourceSyncError(true);
        await tx.deleteFrom('git_source_repos').where('source_id', '=', id).execute();
        for (let i = 0; i < summaries.length; i += 50)
          await tx
            .insertInto('git_source_repos')
            .values(summaries.slice(i, i + 50).map((row) => ({ ...row, source_id: id })))
            .execute();
        await this.audit.record(
          user,
          'git.source.refresh',
          'gitSource',
          id,
          { count: summaries.length },
          tx,
        );
      });
      return { count: summaries.length };
    } catch (error) {
      const denied = error instanceof SourceSyncError && error.denied;
      await db
        .updateTable('git_sources')
        .set({ state: denied ? 'DENIED' : 'PARTIAL', sync_id: null })
        .where('id', '=', id)
        .where('sync_id', '=', ticket)
        .execute();
      throw new ConflictException(
        error instanceof ConflictException ? error.message : new SourceSyncError(denied).message,
      );
    }
  }
}

@Controller('git-sources')
@Roles('ADMIN')
class GitSourceController {
  constructor(private readonly sources: GitSources) {}
  @Get() @Roles('ADMIN', 'OPERATOR') list(@Req() req: AuthRequest) {
    return this.sources.list(req.user.role);
  }
  @Post() add(@Body() dto: SourceSettings, @Req() req: AuthRequest) {
    return this.sources.save(null, dto, req.user.id);
  }
  @Patch(':id') edit(
    @Param('id', ParseUUIDPipe) id: string,
    @Body() dto: SourceSettings,
    @Req() req: AuthRequest,
  ) {
    return this.sources.save(id, dto, req.user.id);
  }
  @Post(':id/refresh') refresh(@Param('id', ParseUUIDPipe) id: string, @Req() req: AuthRequest) {
    return this.sources.refresh(id, req.user.id);
  }
}
@Module({ controllers: [GitSourceController], providers: [GitSources] })
export class GitSourcesModule {}
