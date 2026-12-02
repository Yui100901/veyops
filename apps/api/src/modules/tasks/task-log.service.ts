import { Injectable } from '@nestjs/common';
import {
  appendFileSync,
  closeSync,
  fstatSync,
  mkdirSync,
  openSync,
  readSync,
  statSync,
} from 'node:fs';
import { resolve, dirname, relative } from 'node:path';
import { Subject } from 'rxjs';
import type { Kysely } from 'kysely';
import { dataDirectory } from '../../core/config';
import type { Database } from '../../core/database/schema';
import { missingLogFile, removeDeletedTaskLogs, targetLogDirectory } from './task-log-cleanup';
import { terminalTaskStatuses } from './tasks.types';

const cleanupBatchSize = 100;

export function redactTaskLog(text: string) {
  return text.replace(
    /((?:password|api[_-]?key|access[_-]?token|secret)\s*[=:]\s*)[^\s]+/gi,
    '$1[REDACTED]',
  );
}

@Injectable()
export class TaskLogService {
  readonly changes = new Subject<{ taskId: string }>();
  private readonly dataDir = dataDirectory;
  private cleanupCursor?: string;

  async cleanupDeleted(database: Kysely<Database>, taskIds?: readonly string[]) {
    let ids = taskIds;
    let more = false;
    if (!ids) {
      let pending = database
        .selectFrom('tasks')
        .select('id')
        .where('deleted_at', 'is not', null)
        .where('status', 'in', terminalTaskStatuses)
        .where('lease_owner', 'is', null)
        .where('log_file_key', 'is not', null);
      if (this.cleanupCursor) pending = pending.where('id', '>', this.cleanupCursor);
      const rows = await pending
        .orderBy('id')
        .limit(cleanupBatchSize + 1)
        .execute();
      more = rows.length > cleanupBatchSize;
      ids = rows.slice(0, cleanupBatchSize).map(({ id }) => id);
      this.cleanupCursor = more ? ids.at(-1) : undefined;
    }
    let failed = 0;
    for (let offset = 0; offset < ids.length; offset += cleanupBatchSize) {
      failed += await removeDeletedTaskLogs(
        database,
        this.dataDir,
        ids.slice(offset, offset + cleanupBatchSize),
        (id, createdAt) => this.key(id, createdAt),
      );
    }
    return { failed, more };
  }
  key(taskId: string, at: number): string {
    const date = new Date(at);
    return `logs/${date.getUTCFullYear()}/${String(date.getUTCMonth() + 1).padStart(2, '0')}/${taskId}.log`;
  }
  path(key: string): string {
    const file = resolve(this.dataDir, key);
    if (relative(this.dataDir, file).startsWith('..')) throw new Error('Invalid log path');
    return file;
  }
  append(taskId: string, key: string, text: string): number {
    const file = this.write(key, text);
    this.changes.next({ taskId });
    return statSync(file).size;
  }
  appendTarget(key: string, serverId: string, text: string) {
    this.write(this.targetKey(key, serverId), text);
  }
  readTarget(key: string | null, serverId: string | null, offset = 0) {
    return this.read(key && serverId ? this.targetKey(key, serverId) : null, offset);
  }
  private targetKey(key: string, serverId: string) {
    if (!/^[a-f0-9]{8}(?:-[a-f0-9]{4}){3}-[a-f0-9]{12}$/.test(serverId))
      throw new Error('Invalid log server ID');
    return `${targetLogDirectory(key)}/${serverId}.log`;
  }
  private write(key: string, text: string) {
    const file = this.path(key);
    mkdirSync(dirname(file), { recursive: true });
    // SSH output is also stream-redacted before it reaches either log.
    appendFileSync(file, redactTaskLog(text), { encoding: 'utf8', mode: 0o600 });
    return file;
  }
  read(key: string | null, offset = 0): { content: string; nextOffset: number } {
    return this.readChunk(key, () => offset) ?? { content: '', nextOffset: offset };
  }
  private readChunk(key: string | null, position: (size: number) => number) {
    if (!key) return undefined;
    let fd: number;
    try {
      fd = openSync(this.path(key), 'r');
    } catch (error) {
      if (missingLogFile(error)) return undefined;
      throw error;
    }
    try {
      const size = fstatSync(fd).size;
      const start = Math.max(0, Math.min(size, Math.floor(position(size))));
      const buffer = Buffer.alloc(Math.min(size - start, 256 * 1024));
      const bytes = readSync(fd, buffer, 0, buffer.length, start);
      let end = bytes;
      // End chunks at a UTF-8 boundary so offset based continuation is lossless.
      if (start + bytes < size && end > 0) {
        let lead = end - 1;
        while (lead > 0 && (buffer[lead]! & 0xc0) === 0x80) lead--;
        const first = buffer[lead]!;
        const expected =
          first < 0x80 ? 1 : (first & 0xe0) === 0xc0 ? 2 : (first & 0xf0) === 0xe0 ? 3 : 4;
        if (end - lead < expected) end = lead;
      }
      return { content: buffer.subarray(0, end).toString('utf8'), nextOffset: start + end };
    } finally {
      closeSync(fd);
    }
  }
  tail(key: string | null): string {
    return this.readChunk(key, (size) => Math.max(0, size - 64 * 1024))?.content ?? '';
  }
}
