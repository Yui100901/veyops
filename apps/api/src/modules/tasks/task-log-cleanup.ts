import { lstatSync, readdirSync, realpathSync, rmdirSync, unlinkSync } from 'node:fs';
import { join, relative } from 'node:path';
import type { Kysely } from 'kysely';
import type { Database } from '../../core/database/schema';
import { terminalTaskStatuses } from './tasks.types';

export function missingLogFile(error: unknown) {
  return (error as NodeJS.ErrnoException | null)?.code === 'ENOENT';
}

const taskIdFormat = /^[a-f0-9]{8}(?:-[a-f0-9]{4}){3}-[a-f0-9]{12}$/;
const logKeyFormat = /^logs\/(\d{4})\/(0[1-9]|1[0-2])\/[a-f0-9-]+\.log$/;

export function targetLogDirectory(logKey: string): string {
  return logKey + '.targets';
}

function removeOwnedTargetLogs(path: string) {
  const directory = targetLogDirectory(path);
  const dir = lstatSync(directory, { throwIfNoEntry: false });
  if (!dir) return true;
  if (!dir.isDirectory() || dir.isSymbolicLink() || relative(directory, realpathSync(directory)))
    return false;
  const entries = readdirSync(directory);
  const files = entries.map((entry) => join(directory, entry));
  if (entries.some((entry) => !entry.endsWith('.log') || !taskIdFormat.test(entry.slice(0, -4))))
    return false;
  if (
    files.some((file) => {
      const entry = lstatSync(file);
      return !entry.isFile() || entry.isSymbolicLink() || entry.nlink !== 1;
    })
  )
    return false;
  for (const file of files) unlinkSync(file);
  rmdirSync(directory);
  return true;
}

function removeOwnedLog(root: string, id: string, key: string, expectedKey: string) {
  const logParts = logKeyFormat.exec(key);
  if (!logParts || key !== expectedKey || !taskIdFormat.test(id)) return 'skipped';

  let directory = root;
  for (const part of ['logs', logParts[1]!, logParts[2]!]) {
    directory = join(directory, part);
    const entry = lstatSync(directory, { throwIfNoEntry: false });
    if (!entry) return 'missing';
    if (!entry.isDirectory() || entry.isSymbolicLink()) return 'skipped';
  }
  const path = join(directory, `${id}.log`);
  const file = lstatSync(path, { throwIfNoEntry: false });
  if (
    file &&
    (!file.isFile() ||
      file.isSymbolicLink() ||
      file.nlink !== 1 ||
      relative(path, realpathSync(path)) !== '')
  )
    return 'skipped';
  if (!removeOwnedTargetLogs(path)) return 'skipped';
  // Confirmed imports and exports share their task's log lifecycle.
  for (const suffix of ['.image.tar.gz', '.image.tar.gz.part', '.image-import.tar']) {
    const exportPath = path + suffix;
    const archive = lstatSync(exportPath, { throwIfNoEntry: false });
    if (!archive) continue;
    if (!archive.isFile() || archive.isSymbolicLink()) return 'skipped';
    unlinkSync(exportPath);
  }
  if (!file) return 'missing';
  unlinkSync(path);
  return 'removed';
}

export async function removeDeletedTaskLogs(
  database: Kysely<Database>,
  dataDirectory: string,
  taskIds: readonly string[],
  logKey: (id: string, createdAt: number) => string,
) {
  if (!taskIds.length) return 0;
  let root: string | undefined;
  try {
    root = realpathSync(dataDirectory);
  } catch (error) {
    if (!missingLogFile(error)) throw error;
  }

  return database.transaction().execute(async (tx) => {
    // The deletion marker is committed before cleanup. Lock the rows to serialize
    // cleanup between workers, retaining the key for retry until the files are gone.
    const locked = await tx
      .updateTable('tasks')
      .set((eb) => ({ log_file_key: eb.ref('log_file_key') }))
      .where('id', 'in', taskIds)
      .where('deleted_at', 'is not', null)
      .where('status', 'in', terminalTaskStatuses)
      .where('lease_owner', 'is', null)
      .where('log_file_key', 'is not', null)
      .returning(['id', 'created_at', 'log_file_key'])
      .execute();

    const cleared: string[] = [];
    for (const task of locked) {
      try {
        if (
          !root ||
          removeOwnedLog(root, task.id, task.log_file_key!, logKey(task.id, task.created_at)) !==
            'skipped'
        )
          cleared.push(task.id);
      } catch {
        // A failed or interrupted file operation is retried from the committed tombstone.
      }
    }
    if (cleared.length)
      await tx
        .updateTable('tasks')
        .set({ log_file_key: null, log_size_bytes: 0 })
        .where('id', 'in', cleared)
        .execute();
    return locked.length - cleared.length;
  });
}
