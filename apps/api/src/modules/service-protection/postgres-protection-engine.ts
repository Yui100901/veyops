import { execFile } from 'node:child_process';
import { promisify } from 'node:util';
import { Injectable } from '@nestjs/common';
import { createHash, randomUUID } from 'node:crypto';
import { createReadStream } from 'node:fs';
import { mkdtemp, rm, statfs } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { isAbsolute, join } from 'node:path';
import { SshService, type SshTarget } from '../../infrastructure/ssh/ssh.service';
import { CredentialsService } from '../credentials/credentials.service';
import { shellQuote } from '../pipelines/pipeline.validation';
import { postgresProtectionAgent } from './postgres-protection-agent';

export interface PgLocation {
  target: SshTarget;
  port: number;
  database: string;
  credentialId: string;
  credentialNonce?: string;
}
export interface BackupVault {
  target: SshTarget;
  directory: string;
}
export interface MarkerCheck {
  schema: string;
  table: string;
  column?: string;
  value?: string;
}
export interface PhysicalCopy {
  dumpMajor?: number;
  id: string;
  path: string;
  size: number;
  sha256: string;
  sourceSystemId: string;
  sourceHostId: string;
  storageHostId: string;
}

export type ProtectionStage =
  | 'DUMP'
  | 'TRANSFER_TO_VAULT'
  | 'PUBLISH'
  | 'INSPECT_COPY'
  | 'TRANSFER_TO_DRILL'
  | 'RESTORE_AND_CHECK';
type StageReceipt = (stage: ProtectionStage) => Promise<void>;
const messages = {
  TOOL_VERSION_MISMATCH: 'PostgreSQL 工具与连接的数据库主版本不匹配，或验证库版本早于归档',
  AUTHORIZATION_CHANGED: '服务器或凭据授权已变更',
  BACKUP_FAILED: '数据库一致性导出失败，请检查数据库、客户端版本和读取权限',
  STORAGE_FAILED: '异机副本写入或读取失败，请检查存储连接、目录权限和可用空间',
  INTEGRITY_FAILED: '副本大小或 SHA-256 不一致，或已无法确认副本实物',
  ISOLATION_FAILED: '无法确认备份存储或恢复验证目标与生产源隔离',
  RESTORE_FAILED: '隔离数据库创建或恢复失败，请检查数据库权限和客户端版本',
  CHECK_FAILED: '副本已恢复，但只读验证未通过',
  CLEANUP_FAILED: '专用临时资源清理失败，请核查本次任务',
} as const;
type Code = keyof typeof messages;
export class ProtectionEngineError extends Error {
  constructor(readonly code: Code) {
    super(messages[code]);
  }
}

type Args = Record<string, unknown>;
const uuid = /^[a-f0-9]{8}(?:-[a-f0-9]{4}){3}-[a-f0-9]{12}$/;
const sha256 = /^[a-f0-9]{64}$/;
const systemId = /^[0-9]{1,20}$/;
const command = 'exec python3 -I -S -c ' + shellQuote(postgresProtectionAgent);
const timeout = 1800;
function vaultDirectory(vault: BackupVault) {
  const path = vault.directory;
  if (
    !path.startsWith('/') ||
    path.length > 2048 ||
    /[\x00-\x1f\x7f]/.test(path) ||
    path
      .slice(1)
      .split('/')
      .some((p) => !p || ['.', '..', '.veyops-postgres'].includes(p))
  ) {
    throw new ProtectionEngineError('STORAGE_FAILED');
  }
  return path;
}
function storedPath(id: string, vault: BackupVault) {
  if (!uuid.test(id)) throw new ProtectionEngineError('STORAGE_FAILED');
  return vaultDirectory(vault) + '/.veyops-postgres/' + id + '.dump';
}
function matchesCopy(copy: PhysicalCopy, vault: BackupVault) {
  if (
    storedPath(copy.id, vault) !== copy.path ||
    !sha256.test(copy.sha256) ||
    !sha256.test(copy.sourceHostId) ||
    !sha256.test(copy.storageHostId) ||
    !systemId.test(copy.sourceSystemId) ||
    copy.sourceHostId === copy.storageHostId ||
    !Number.isSafeInteger(copy.size) ||
    (copy.dumpMajor !== undefined && (!Number.isInteger(copy.dumpMajor) || copy.dumpMajor < 10)) ||
    copy.size <= 0
  ) {
    throw new ProtectionEngineError('INTEGRITY_FAILED');
  }
}
async function withLocalArchive<T>(work: (path: string) => Promise<T>, size: number) {
  const dir = await mkdtemp(join(tmpdir(), 'veyops-pg-relay-'));
  try {
    const space = await statfs(dir, { bigint: true });
    if (space.bavail * space.bsize < BigInt(size))
      throw new ProtectionEngineError('STORAGE_FAILED');
    return await work(join(dir, 'archive'));
  } finally {
    await rm(dir, { recursive: true, force: true });
  }
}
async function verifyLocal(path: string, bytes: number, digest: string, signal?: AbortSignal) {
  const hash = createHash('sha256');
  let seen = 0;
  for await (const buffer of createReadStream(path, { signal })) {
    seen += buffer.length;
    if (seen > bytes) throw new ProtectionEngineError('INTEGRITY_FAILED');
    hash.update(buffer);
  }
  if (seen !== bytes || hash.digest('hex') !== digest)
    throw new ProtectionEngineError('INTEGRITY_FAILED');
}
async function guarded<T>(code: Code, operation: () => Promise<T>) {
  try {
    return await operation();
  } catch (error) {
    throw error instanceof ProtectionEngineError ? error : new ProtectionEngineError(code);
  }
}

@Injectable()
export class PostgresProtectionEngine {
  constructor(
    private readonly ssh: SshService,
    private readonly credentials: CredentialsService,
  ) {}

  private async remote(
    target: SshTarget,
    action: string,
    args: Args,
    code: Code,
    signal?: AbortSignal,
  ) {
    return guarded(code, async () => {
      const reply = await this.ssh.execute(target, command, {
        timeout,
        signal,
        captureStdout: true,
        variables: {
          variables: { VEYOPS_PG_REQUEST: JSON.stringify({ ...args, action }) },
          secretVariables: {},
        },
      });
      if (reply.exitCode || reply.signal || !reply.stdout || reply.stdout.length > 4096)
        throw new ProtectionEngineError(code);
      const result = JSON.parse(reply.stdout);
      if (result.ok !== true || !result.result || typeof result.result !== 'object') {
        const reported = result.code;
        throw new ProtectionEngineError(
          typeof reported === 'string' && Object.hasOwn(messages, reported)
            ? (reported as Code)
            : code,
        );
      }
      return result.result as Record<string, unknown>;
    });
  }
  private async host(target: SshTarget, code: Code, signal?: AbortSignal) {
    const { hostId } = await this.remote(target, 'identity', {}, code, signal);
    if (typeof hostId !== 'string' || !sha256.test(hostId))
      throw new ProtectionEngineError('ISOLATION_FAILED');
    return hostId;
  }
  private async login(location: PgLocation, code: Code) {
    return guarded(code, async () => {
      const { username, password } = await this.credentials.decrypt(
        location.credentialId,
        location.credentialNonce,
      );
      if (
        !username ||
        !password ||
        !location.database ||
        /[=\0\r\n]/.test(location.database) ||
        location.database.includes('://') ||
        Buffer.byteLength(location.database) > 63 ||
        !Number.isInteger(location.port) ||
        location.port < 1 ||
        location.port > 65535
      )
        throw new ProtectionEngineError(code);
      return { username, password, port: location.port, database: location.database };
    });
  }
  private async staged<T>(
    target: SshTarget,
    hostId: string,
    directory: string | undefined,
    code: Code,
    signal: AbortSignal | undefined,
    work: (args: Args, path: string) => Promise<T>,
  ) {
    const stageId = randomUUID();
    const args = { hostId, stageId, ...(directory ? { directory } : {}) };
    const path =
      (directory ? directory + '/.veyops-postgres' : '/tmp') + '/veyops-pg-' + stageId + '/archive';
    const result = await this.remote(target, 'stage', args, code, signal);
    if (result.stage !== path) throw new ProtectionEngineError(code);
    let failed = false;
    try {
      return await work(args, path);
    } catch (error) {
      failed = true;
      throw error;
    } finally {
      // Cancellation does not cancel removal. Preserve the primary stage's failure when
      // the same transport interruption also prevents temporary-file cleanup.
      try {
        await this.remote(target, 'cleanup', args, 'CLEANUP_FAILED', AbortSignal.timeout(15_000));
      } catch (error) {
        if (!failed) throw error;
      }
    }
  }
  private async transfer(
    source: SshTarget,
    sourcePath: string,
    target: SshTarget,
    targetPath: string,
    copy: PhysicalCopy,
    signal?: AbortSignal,
  ) {
    const binary = process.env.VEYOPS_PG_ARCHIVE_GO_BINARY;
    if (!binary) {
      return withLocalArchive(async (local) => {
        await this.ssh.download(source, sourcePath, local, { timeout, signal });
        await verifyLocal(local, copy.size, copy.sha256, signal);
        await this.ssh.upload(target, local, targetPath, { timeout, signal });
      }, copy.size);
    }
    if (!isAbsolute(binary)) throw new ProtectionEngineError('STORAGE_FAILED');
    const endpoint = async (host: SshTarget, path: string) => {
      if (!host.credentialId || !host.hostKeyFingerprint)
        throw new ProtectionEngineError('STORAGE_FAILED');
      const secret = await this.credentials.decrypt(host.credentialId, host.credentialNonce);
      return {
        id: host.id,
        host: host.host,
        port: host.port,
        username: host.username,
        fingerprint: host.hostKeyFingerprint,
        path,
        secret,
      };
    };
    const request = {
      source: await endpoint(source, sourcePath),
      target: await endpoint(target, targetPath),
      size: copy.size,
      sha256: copy.sha256,
    };
    const child = promisify(execFile)(binary, ['pg-archive-transfer'], {
      timeout: timeout * 1000,
      signal,
      maxBuffer: 4096,
    });
    child.child.stdin?.on('error', () => {});
    child.child.stdin?.end(JSON.stringify(request));
    try {
      await child;
    } catch (error) {
      if ((error as { stderr?: string }).stderr?.trim() === 'PG_ARCHIVE_INTEGRITY')
        throw new ProtectionEngineError('INTEGRITY_FAILED');
      throw new ProtectionEngineError('STORAGE_FAILED');
    }
  }

  async backup(
    id: string,
    source: PgLocation,
    vault: BackupVault,
    signal?: AbortSignal,
    enter?: StageReceipt,
  ): Promise<PhysicalCopy> {
    const path = storedPath(id, vault);
    if (source.target.id === vault.target.id) throw new ProtectionEngineError('ISOLATION_FAILED');
    const [sourceHostId, storageHostId] = await Promise.all([
      this.host(source.target, 'BACKUP_FAILED', signal),
      this.host(vault.target, 'STORAGE_FAILED', signal),
    ]);
    if (sourceHostId === storageHostId) throw new ProtectionEngineError('ISOLATION_FAILED');
    const login = await this.login(source, 'BACKUP_FAILED');
    return this.staged(
      source.target,
      sourceHostId,
      undefined,
      'BACKUP_FAILED',
      signal,
      async (args, sourceFile) => {
        await enter?.('DUMP');
        const dump = await this.remote(
          source.target,
          'dump',
          { ...args, ...login },
          'BACKUP_FAILED',
          signal,
        );
        if (
          typeof dump.dumpMajor !== 'number' ||
          !Number.isInteger(dump.dumpMajor) ||
          dump.dumpMajor < 10 ||
          typeof dump.sha256 !== 'string' ||
          !sha256.test(dump.sha256) ||
          typeof dump.size !== 'number' ||
          !Number.isSafeInteger(dump.size) ||
          dump.size <= 0 ||
          typeof dump.sourceSystemId !== 'string' ||
          !systemId.test(dump.sourceSystemId)
        )
          throw new ProtectionEngineError('BACKUP_FAILED');
        const copy = {
          id,
          path,
          size: dump.size,
          dumpMajor: dump.dumpMajor,
          sha256: dump.sha256,
          sourceSystemId: dump.sourceSystemId,
          sourceHostId,
          storageHostId,
        };
        return guarded('STORAGE_FAILED', async () => {
          await this.staged(
            vault.target,
            storageHostId,
            vault.directory,
            'STORAGE_FAILED',
            signal,
            async (store, destination) => {
              await enter?.('TRANSFER_TO_VAULT');
              await this.transfer(
                source.target,
                sourceFile,
                vault.target,
                destination,
                copy,
                signal,
              );
              await enter?.('PUBLISH');
              await this.remote(
                vault.target,
                'publish',
                { ...store, id, sha256: copy.sha256, size: copy.size },
                'STORAGE_FAILED',
                signal,
              );
            },
          );
          return copy;
        });
      },
    );
  }
  async verify(
    copy: PhysicalCopy,
    vault: BackupVault,
    validation: PgLocation,
    check: MarkerCheck | null,
    currentSource: PgLocation,
    signal?: AbortSignal,
    enter?: StageReceipt,
  ) {
    matchesCopy(copy, vault);
    const vaultArgs = {
      directory: vault.directory,
      id: copy.id,
      hostId: copy.storageHostId,
      sha256: copy.sha256,
      size: copy.size,
    };
    await enter?.('INSPECT_COPY');
    await this.remote(vault.target, 'inspect', vaultArgs, 'STORAGE_FAILED', signal);
    const [targetHost, productionHost] = await Promise.all([
      this.host(validation.target, 'RESTORE_FAILED', signal),
      this.host(currentSource.target, 'ISOLATION_FAILED', signal),
    ]);
    if (targetHost === copy.sourceHostId || targetHost === productionHost)
      throw new ProtectionEngineError('ISOLATION_FAILED');
    const sourceLogin = await this.login(currentSource, 'ISOLATION_FAILED');
    const current = await this.remote(
      currentSource.target,
      'cluster',
      {
        hostId: productionHost,
        ...sourceLogin,
      },
      'ISOLATION_FAILED',
      signal,
    );
    if (typeof current.systemId !== 'string' || !systemId.test(current.systemId))
      throw new ProtectionEngineError('ISOLATION_FAILED');
    const login = await this.login(validation, 'RESTORE_FAILED');
    return this.staged(
      validation.target,
      targetHost,
      undefined,
      'RESTORE_FAILED',
      signal,
      async (args, destination) => {
        await enter?.('TRANSFER_TO_DRILL');
        await guarded('STORAGE_FAILED', () =>
          this.transfer(vault.target, copy.path, validation.target, destination, copy, signal),
        );
        await enter?.('RESTORE_AND_CHECK');
        const report = await this.remote(
          validation.target,
          'restore',
          {
            ...args,
            ...login,
            sourceSystemId: copy.sourceSystemId,
            currentSourceSystemId: current.systemId,
            dumpMajor: copy.dumpMajor,
            size: copy.size,
            sha256: copy.sha256,
            check,
          },
          'RESTORE_FAILED',
          signal,
        );
        if (
          typeof report.database !== 'string' ||
          !/^veyops_verify_[0-9a-f]{32}$/.test(report.database) ||
          typeof report.systemId !== 'string' ||
          !systemId.test(report.systemId) ||
          report.systemId === copy.sourceSystemId
        )
          throw new ProtectionEngineError('RESTORE_FAILED');
        return {
          database: report.database,
          systemId: report.systemId,
          restoreMajor: report.restoreMajor,
        };
      },
    );
  }
  async remove(copy: PhysicalCopy, vault: BackupVault, signal?: AbortSignal) {
    matchesCopy(copy, vault);
    await this.remote(
      vault.target,
      'remove',
      {
        directory: vault.directory,
        id: copy.id,
        hostId: copy.storageHostId,
        sha256: copy.sha256,
        size: copy.size,
      },
      'CLEANUP_FAILED',
      signal,
    );
  }
}
