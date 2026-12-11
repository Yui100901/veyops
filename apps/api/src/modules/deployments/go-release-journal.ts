import { ConflictException } from '@nestjs/common';
import { execFile } from 'node:child_process';
import { isAbsolute, resolve as resolvePath } from 'node:path';
import { workspaceRoot } from '../../core/config';

export function journalBinary() {
  // An in-memory SQLite database belongs to the process that opened it.
  if (process.env.DATABASE_CLIENT !== 'postgres' && process.env.DATABASE_PATH === ':memory:')
    return;
  return process.env.VEYOPS_RELEASE_JOURNAL_GO_BINARY || process.env.VEYOPS_RELEASE_GO_BINARY;
}

export async function writeReleaseRecord(binary: string, input: object): Promise<boolean> {
  if (!isAbsolute(binary)) throw new Error('Go 发布程序需要使用绝对路径');
  const result = await new Promise<{ applied: boolean; conflict?: string }>((resolve, reject) => {
    const child = execFile(
      binary,
      ['release-journal'],
      {
        timeout: 30_000,
        maxBuffer: 4096,
        windowsHide: true,
        encoding: 'utf8',
        env: {
          ...process.env,
          DATABASE_PATH: resolvePath(
            workspaceRoot,
            process.env.DATABASE_PATH || 'data/database/app.db',
          ),
        },
      },
      (error, stdout) => {
        if (error) return reject(new Error('Go 发布记录事务失败'));
        try {
          const reply = JSON.parse(stdout);
          if (typeof reply.applied !== 'boolean') throw new Error();
          resolve(reply);
        } catch {
          reject(new Error('Go 发布记录回执无效'));
        }
      },
    );
    child.stdin?.on('error', () => {});
    child.stdin?.end(JSON.stringify(input));
  });
  if (result.conflict) throw new ConflictException(result.conflict);
  return result.applied;
}
