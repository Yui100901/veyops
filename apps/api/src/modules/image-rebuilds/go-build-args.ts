import { BadRequestException, ConflictException } from '@nestjs/common';
import { execFile } from 'node:child_process';
import { isAbsolute, resolve } from 'node:path';
import { workspaceRoot } from '../../core/config';
import type { BuildArgPin, BuildArgRef, BuildArgChange } from './build-args';

interface Resolution {
  pins: BuildArgPin[];
  changes: BuildArgChange[];
  values?: Record<string, string>;
  error?: string;
  status?: number;
}
export function nativeBuildArgsBinary() {
  if (process.env.DATABASE_CLIENT !== 'postgres' && process.env.DATABASE_PATH === ':memory:')
    return;
  return process.env.VEYOPS_REBUILD_ARGS_GO_BINARY;
}

export function nativeBuildArgs(
  binary: string,
  projectId: string,
  refs: BuildArgRef[],
  previous: BuildArgPin[],
  materialize: boolean,
  signal?: AbortSignal,
): Promise<Resolution> {
  if (!isAbsolute(binary)) throw Error('Go 重建程序需要绝对路径');
  return new Promise((accept, reject) => {
    const child = execFile(
      binary,
      ['resolve-build-args'],
      {
        signal,
        timeout: 25_000,
        encoding: 'utf8',
        maxBuffer: 4 * 1024 * 1024,
        env: {
          ...process.env,
          DATABASE_PATH: resolve(
            workspaceRoot,
            process.env.DATABASE_PATH || 'data/database/app.db',
          ),
        },
      },
      (error, stdout) => {
        if (error) return reject(Error('无法核对构建参数来源'));
        try {
          const result: Resolution = JSON.parse(stdout);
          if (result.error)
            throw result.status === 400
              ? new BadRequestException(result.error)
              : new ConflictException(result.error);
          accept(result);
        } catch (err) {
          reject(err);
        }
      },
    );
    child.stdin?.on('error', () => {});
    child.stdin?.end(JSON.stringify({ projectId, refs, previous, materialize }));
  });
}
