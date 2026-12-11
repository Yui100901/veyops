import { ForbiddenException, HttpException, Injectable, NotFoundException } from '@nestjs/common';
import { randomUUID } from 'node:crypto';
import { createWriteStream } from 'node:fs';
import { join, resolve } from 'node:path';
import { mkdir, mkdtemp, rm, link, stat } from 'node:fs/promises';
import { pipeline } from 'node:stream/promises';
import { StreamableFile } from '@nestjs/common';
import type { Readable } from 'node:stream';
import { workspaceRoot, encryptionKey } from '../../core/config';
import { DatabaseService } from '../../core/database/database.service';
import { AuditService } from '../audit/audit.service';
import { summary, maxPackage, type Manifest } from '../../infrastructure/docker/app-transfer/types';
import { meter } from '../../infrastructure/docker/app-transfer/volume';
import { compose, recoveryKey, rewrap, seal, unpack } from './bundle';
import { importDMMaterial } from './dm-import';
import type { Transaction } from 'kysely';
import type { Database } from '../../core/database/schema';
@Injectable()
export class AppPackages {
  constructor(
    readonly store: DatabaseService,
    readonly audit: AuditService,
  ) {}
  private root = resolve(workspaceRoot, process.env.DATA_DIR || 'data', 'app-transfers');
  async temp<T>(fn: (dir: string) => Promise<T>) {
    await mkdir(this.root, { recursive: true, mode: 0o700 });
    const dir = await mkdtemp(join(this.root, 'work-'));
    try {
      return await fn(dir);
    } finally {
      await rm(dir, { recursive: true, force: true });
    }
  }
  private path(id: string) {
    return join(this.root, id + '.veyapp');
  }
  async row(id: string) {
    const r = await this.store.db
      .selectFrom('docker_app_packages')
      .selectAll()
      .where('id', '=', id)
      .executeTakeFirst();
    if (!r) throw new NotFoundException('应用备份包不存在');
    return r;
  }
  async list() {
    return (
      await this.store.db
        .selectFrom('docker_app_packages')
        .select(['id', 'name', 'bytes', 'signature', 'created_at'])
        .orderBy('created_at', 'desc')
        .limit(100)
        .execute()
    ).map((r) => ({ ...r, bytes: Number(r.bytes) }));
  }
  async use<T>(id: string, signal: AbortSignal, fn: (m: Manifest, dir: string) => Promise<T>) {
    await this.row(id);
    return this.temp(async (dir) => {
      const { manifest } = await unpack(this.path(id), encryptionKey(), dir, signal);
      return fn(manifest, dir);
    });
  }
  private async register(
    id: string,
    name: string,
    actor: string,
    staged: string,
    signal: AbortSignal,
    guard?: (tx: Transaction<Database>) => Promise<void>,
  ) {
    const { manifest, signatureState } = await this.temp((dir) =>
      unpack(staged, encryptionKey(), dir, signal),
    );
    const bytes = (await stat(staged)).size;
    await link(staged, this.path(id));
    try {
      await this.store.db.transaction().execute(async (tx) => {
        signal.throwIfAborted();
        await guard?.(tx);
        await tx
          .insertInto('docker_app_packages')
          .values({
            id,
            name,
            actor_id: actor,
            bytes,
            signature: signatureState,
            created_at: Date.now(),
            summary_json: JSON.stringify(summary(manifest)),
          })
          .execute();
        await this.audit.record(
          actor,
          'app-transfer.package.register',
          'app-package',
          id,
          { bytes },
          tx,
        );
      });
    } catch (error) {
      await rm(this.path(id), { force: true });
      throw error;
    }
    return { id, name, bytes, signature: signatureState };
  }
  async capture(
    id: string,
    name: string,
    user: string,
    m: Manifest,
    dir: string,
    signal: AbortSignal,
    guard: (tx: Transaction<Database>) => Promise<void>,
  ) {
    const output = join(dir, 'sealed');
    await seal(dir, m, output, encryptionKey(), signal);
    return this.register(id, name, user, output, signal, guard);
  }
  private dmImports = 0;
  async importDM(stream: Readable, contentType: string, user: string) {
    const binary = process.env.VEYOPS_APP_TRANSFER_GO_BINARY;
    if (!binary)
      throw new HttpException('请先配置 Go 应用包程序 VEYOPS_APP_TRANSFER_GO_BINARY', 503);
    if (this.dmImports >= 2) throw new HttpException('其他应用包正在登记', 429);
    const id = randomUUID();
    const signal = AbortSignal.timeout(1800000);
    this.dmImports++;
    try {
      return await this.temp(async (dir) => {
        const m = await importDMMaterial(binary, dir, stream, contentType, signal);
        return this.capture(
          id,
          'dm v1 · ' + m.containers[0].name,
          user,
          m,
          dir,
          signal,
          async (tx) => {
            const current = await tx
              .selectFrom('users')
              .select('id')
              .where('id', '=', user)
              .where('status', '=', 'ACTIVE')
              .where('role', '=', 'ADMIN')
              .executeTakeFirst();
            if (!current) throw new ForbiddenException('仅管理员可登记 dm 包');
          },
        );
      });
    } finally {
      this.dmImports--;
    }
  }
  async import(stream: Readable, key: string, user: string) {
    const recovery = recoveryKey(key);
    return this.temp(async (dir) => {
      const file = join(dir, 'import'),
        staged = join(dir, 'sealed');
      const signal = AbortSignal.timeout(1800000);
      await pipeline(
        stream,
        meter(maxPackage + 4096),
        createWriteStream(file, { mode: 0o600, flags: 'wx' }),
        { signal },
      );
      const wrapped = await rewrap(file, recovery, encryptionKey());
      await pipeline(wrapped, createWriteStream(staged, { mode: 0o600, flags: 'wx' }), { signal });
      const id = randomUUID();
      return this.register(id, '离线导入 ' + id.slice(0, 8), user, staged, signal);
    });
  }
  private tickets = new Map<string, { id: string; key: string; user: string; expires: number }>();
  async ticket(id: string, key: string, user: string) {
    await this.row(id);
    recoveryKey(key);
    for (const [t, v] of this.tickets) if (v.expires < Date.now()) this.tickets.delete(t);
    if (this.tickets.size >= 128) throw new Error('下载请求过多');
    const ticket = randomUUID();
    this.tickets.set(ticket, { id, key, user, expires: Date.now() + 60000 });
    return { ticket };
  }
  async redeem(id: string, ticket: string, user: string) {
    const entry = this.tickets.get(ticket);
    if (!entry || entry.user !== user || entry.id !== id || entry.expires < Date.now())
      throw new NotFoundException('下载链接已过期');
    this.tickets.delete(ticket);
    return this.download(id, entry.key, user);
  }
  private async download(id: string, key: string, user: string) {
    await this.row(id);
    const stream = await rewrap(this.path(id), encryptionKey(), recoveryKey(key));
    await this.audit.record(user, 'app-transfer.package.export', 'app-package', id, {});
    return new StreamableFile(stream, {
      type: 'application/octet-stream',
      disposition: 'attachment; filename="' + id + '.veyapp"',
    });
  }
  async compose(id: string) {
    const row = await this.row(id);
    return { text: compose(JSON.parse(row.summary_json)) };
  }
  async details(id: string) {
    const r = await this.row(id);
    return {
      id,
      name: r.name,
      summary: JSON.parse(r.summary_json),
      signature: r.signature,
      bytes: Number(r.bytes),
    };
  }
}
