import { execFile } from 'node:child_process';
import { isAbsolute } from 'node:path';
import { workspaceRoot } from '../../core/config';
import { resolve as absolute } from 'node:path';
import type { ArtifactCleanupRef } from './artifact-cleanup.service';

type Cursor = { createdAt: number; id: string };
type Page = { refs: ArtifactCleanupRef[]; after?: Cursor };
export function retentionPage(
  binary: string,
  now: number,
  persistent: boolean,
  after?: Cursor,
): Promise<Page> {
  if (!isAbsolute(binary)) throw Error('Go 保留清理程序需要绝对路径');
  return new Promise((resolve, reject) => {
    const child = execFile(
      binary,
      ['artifact-retention'],
      {
        timeout: 35_000,
        maxBuffer: 256 * 1024,
        encoding: 'utf8',
        env: {
          ...process.env,
          DATABASE_PATH: absolute(
            workspaceRoot,
            process.env.DATABASE_PATH || 'data/database/app.db',
          ),
        },
      },
      (error, stdout) => {
        if (error) return reject(Error('读取产物保留策略或候选实例失败'));
        try {
          resolve(JSON.parse(stdout) as Page);
        } catch {
          reject(Error('产物保留清理回执无效'));
        }
      },
    );
    child.stdin?.on('error', () => {});
    child.stdin?.end(JSON.stringify({ now, persistent, after }));
  });
}
