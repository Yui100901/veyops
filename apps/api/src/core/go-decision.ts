import {
  BadRequestException,
  ConflictException,
  ForbiddenException,
  NotFoundException,
  ServiceUnavailableException,
} from '@nestjs/common';
import { execFile } from 'node:child_process';
import { isAbsolute, resolve } from 'node:path';
import { workspaceRoot } from './config';

type Request =
  | { operation: 'reject-proposal'; actor: string; id: string }
  | { operation: 'cancel-flow'; actor: string; id: string; project: string };
type Receipt = { code: number; message?: string; runs?: string[] };

export async function goDatabaseCommand<T>(
  binary: string,
  command: 'apply-decision' | 'tool-receipt',
  request: unknown,
): Promise<T> {
  if (!isAbsolute(binary)) throw new ServiceUnavailableException('Go 决策程序需要使用绝对路径');
  const env = { ...process.env };
  if ((env.DATABASE_CLIENT || 'sqlite') === 'sqlite') {
    if (env.DATABASE_PATH === ':memory:')
      throw new ServiceUnavailableException('Go 决策程序需要共享的数据库文件');
    env.DATABASE_PATH = resolve(workspaceRoot, env.DATABASE_PATH || 'data/database/app.db');
  }
  return new Promise<T>((done, fail) => {
    const unavailable = () => fail(new ServiceUnavailableException('无法确认操作结果，请重试'));
    const child = execFile(
      binary,
      [command],
      { env, windowsHide: true, timeout: 30_000, maxBuffer: 4 << 20 },
      (error, stdout) => {
        if (error) return unavailable();
        try {
          done(JSON.parse(stdout));
        } catch {
          unavailable();
        }
      },
    );
    child.stdin?.on('error', unavailable);
    child.stdin?.end(JSON.stringify(request));
  });
}

// A configured worker owns the write. A lost reply must never repeat the mutation in TypeScript.
export async function applyGoDecision(request: Request): Promise<string[] | undefined> {
  const binary = process.env.VEYOPS_DECISION_GO_BINARY;
  if (!binary) return undefined;
  const receipt = await goDatabaseCommand<Receipt>(binary, 'apply-decision', request);
  if (
    typeof receipt?.code !== 'number' ||
    (receipt.runs !== undefined &&
      (!Array.isArray(receipt.runs) || receipt.runs.some((id) => typeof id !== 'string')))
  )
    throw new ServiceUnavailableException('Go 决策程序返回了未知状态');
  switch (receipt.code) {
    case 200:
      return receipt.runs ?? [];
    case 400:
      throw new BadRequestException(receipt.message);
    case 403:
      throw new ForbiddenException(receipt.message);
    case 404:
      throw new NotFoundException(receipt.message);
    case 409:
      throw new ConflictException(receipt.message);
    default:
      throw new ServiceUnavailableException('Go 决策程序返回了未知状态');
  }
}
