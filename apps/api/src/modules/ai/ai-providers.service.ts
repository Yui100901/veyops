import { BadRequestException, Injectable, NotFoundException } from '@nestjs/common';
import { randomUUID } from 'node:crypto';
import type { Kysely, Selectable, Transaction } from 'kysely';
import type { AiProvidersTable, Database } from '../../core/database/schema';
import { CredentialsService } from '../credentials/credentials.service';
import { AuditService } from '../audit/audit.service';
import { AiRepository } from './ai.repository';
import type { CreateAiProviderDto, UpdateAiProviderDto } from './ai.dto';
import {
  completionUrl,
  OpenAiCompatibleService,
} from '../../infrastructure/ai-provider/openai-compatible.service';

@Injectable()
export class AiProvidersService {
  constructor(
    private readonly repository: AiRepository,
    private readonly credentials: CredentialsService,
    private readonly wire: OpenAiCompatibleService,
    private readonly audit: AuditService,
  ) {}
  async list(db?: Kysely<Database>) {
    return (await this.repository.providers(db)).map((p) => ({
      id: p.id,
      name: p.name,
      baseUrl: p.base_url,
      model: p.model,
      credentialId: p.credential_id,
      configured: p.credential_status === 'ACTIVE',
      timeoutSeconds: p.timeout_seconds,
      enabled: p.enabled === 1,
      createdAt: p.created_at,
    }));
  }
  async create(input: CreateAiProviderDto, userId: string, reuseInitialConfig = false) {
    completionUrl(input.baseUrl);
    return this.repository.providerChange(async (tx) => {
      if (reuseInitialConfig) {
        const existing = (await this.list(tx)).find(
          (p) =>
            p.name === input.name &&
            p.baseUrl === input.baseUrl.replace(/\/+$/, '') &&
            p.model === input.model,
        );
        if (existing) return existing;
      }
      const credentialId = await this.credential(input, userId, tx);
      const enabled =
        input.enabled ??
        (Boolean(credentialId) &&
          !(await this.repository.providers(tx)).some(
            (provider) => provider.enabled === 1 || provider.credential_status === 'ACTIVE',
          ));
      const id = randomUUID();
      if (enabled) await this.activate(tx, id, credentialId);
      await tx
        .insertInto('ai_providers')
        .values({
          id,
          name: input.name,
          base_url: input.baseUrl.replace(/\/+$/, ''),
          model: input.model,
          credential_id: credentialId,
          timeout_seconds: input.timeoutSeconds ?? 60,
          enabled: enabled ? 1 : 0,
          created_at: Date.now(),
        })
        .execute();
      await this.audit.record(userId, 'ai.provider.create', 'ai_provider', id, { enabled }, tx);
      return (await this.list(tx)).find((p) => p.id === id)!;
    });
  }
  private async credential(
    input: { apiKey?: string; credentialId?: string; name?: string },
    userId: string,
    tx: Transaction<Database>,
  ) {
    if (input.apiKey && input.credentialId)
      throw new BadRequestException('API Key 与凭据引用只能选择一种');
    if (input.apiKey)
      return (
        await this.credentials.create(
          {
            name: `AI · ${input.name || 'Provider'}`,
            type: 'API_KEY',
            secret: { apiKey: input.apiKey },
          },
          userId,
          tx,
        )
      ).id;
    if (!input.credentialId) return null;
    await this.requireCredential(tx, input.credentialId);
    return input.credentialId;
  }

  private async requireCredential(tx: Transaction<Database>, id: string | null) {
    const credential =
      id &&
      (await this.credentials.list(tx)).find(
        (item) => item.id === id && item.type === 'API_KEY' && item.status === 'ACTIVE',
      );
    if (!credential) throw new BadRequestException('请选择启用的 API_KEY 凭据');
  }

  private async activate(tx: Transaction<Database>, id: string, credentialId: string | null) {
    await this.requireCredential(tx, credentialId);
    await tx
      .updateTable('ai_providers')
      .set({ enabled: 0 })
      .where('enabled', '=', 1)
      .where('id', '!=', id)
      .execute();
  }

  async update(id: string, input: UpdateAiProviderDto, userId: string) {
    if (input.baseUrl) completionUrl(input.baseUrl);
    return this.repository.providerChange(async (tx) => {
      const row = await this.repository.provider(id, tx);
      const credentialId =
        input.apiKey || input.credentialId
          ? await this.credential(input, userId, tx)
          : row.credential_id;
      if (input.enabled) await this.activate(tx, id, credentialId);
      await tx
        .updateTable('ai_providers')
        .set({
          name: input.name,
          base_url: input.baseUrl?.replace(/\/+$/, ''),
          model: input.model,
          credential_id: credentialId,
          timeout_seconds: input.timeoutSeconds,
          enabled: input.enabled === undefined ? undefined : input.enabled ? 1 : 0,
        })
        .where('id', '=', id)
        .execute();
      await this.audit.record(
        userId,
        'ai.provider.update',
        'ai_provider',
        id,
        { enabled: input.enabled },
        tx,
      );
      return (await this.list(tx)).find((p) => p.id === id)!;
    });
  }
  async remove(id: string, userId: string) {
    return this.repository.providerChange(async (tx) => {
      await this.repository.provider(id, tx);
      await tx.deleteFrom('ai_providers').where('id', '=', id).execute();
      await this.audit.record(userId, 'ai.provider.delete', 'ai_provider', id, {}, tx);
      return { success: true };
    });
  }

  async resolve() {
    const provider = await this.repository.activeProvider();
    if (!provider)
      throw new BadRequestException('尚未配置并启用 AI Provider，请在系统设置中启用一个连接');
    return this.connection(provider);
  }

  private async connection(provider: Selectable<AiProvidersTable>) {
    if (!provider.credential_id) throw new BadRequestException('所选 AI Provider 尚未配置 API Key');
    const secret = await this.credentials.decrypt(provider.credential_id);
    if (!secret.apiKey) throw new BadRequestException('AI Provider 凭据不包含 API Key');
    return {
      id: provider.id,
      baseUrl: provider.base_url,
      model: provider.model,
      timeoutSeconds: provider.timeout_seconds,
      apiKey: secret.apiKey,
    };
  }
  async test(id: string, userId: string) {
    const c = await this.connection(await this.repository.provider(id));
    const result = await this.wire.complete(c, [{ role: 'user', content: 'Reply with OK only.' }]);
    if (!result.content) throw new NotFoundException('模型未返回文本，请检查模型配置');
    await this.audit.record(userId, 'ai.provider.test', 'ai_provider', id);
    return { success: true, model: c.model, message: result.content.slice(0, 300) };
  }
}
