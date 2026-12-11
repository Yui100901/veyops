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

// A configured worker owns the write. A lost reply must never repeat the mutation in TypeScript.
export async function applyGoDecision(request: Request): Promise<string[] | undefined> {
  const binary = process.env.VEYOPS_DECISION_GO_BINARY;
  if (!binary) return undefined;
  if (!isAbsolute(binary)) throw new ServiceUnavailableException('Go 决策程序需要使用绝对路径');
  const env = { ...process.env };
  if ((env.DATABASE_CLIENT || 'sqlite') === 'sqlite') {
    if (env.DATABASE_PATH === ':memory:')
      throw new ServiceUnavailableException('Go 决策程序需要共享的数据库文件');
    env.DATABASE_PATH = resolve(workspaceRoot, env.DATABASE_PATH || 'data/database/app.db');
  }
  const receipt = await new Promise<Receipt>((done, fail) => {
    const unavailable = () => fail(new ServiceUnavailableException('无法确认操作结果，请重试'));
    const child = execFile(
      binary,
      ['apply-decision'],
      { env, windowsHide: true, timeout: 30_000, maxBuffer: 4 << 20 },
      (error, stdout) => {
        if (error) return unavailable();
        try {
          const parsed = JSON.parse(stdout) as Receipt;
          if (
            typeof parsed?.code !== 'number' ||
            (parsed.runs !== undefined &&
              (!Array.isArray(parsed.runs) || parsed.runs.some((id) => typeof id !== 'string')))
          )
            return unavailable();
          done(parsed);
        } catch {
          unavailable();
        }
      },
    );
    child.stdin?.on('error', unavailable);
    child.stdin?.end(JSON.stringify(request));
  });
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
