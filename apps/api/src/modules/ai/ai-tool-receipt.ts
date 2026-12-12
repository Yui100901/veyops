import { ConflictException, ForbiddenException, ServiceUnavailableException } from '@nestjs/common';
import { createHash } from 'node:crypto';
import { goDatabaseCommand } from '../../core/go-decision';

export interface TurnScope {
  actor: string;
  role: string;
  conversation: string;
  chatLease: string;
  run: string;
  access: string;
  policyOrder: string[];
  mode: string;
  resources: string;
}
export interface ToolInvocation extends TurnScope {
  callID: string;
  tool: string;
  digest: string;
  token: string;
}
export async function modelGrant(binary: string, scope: TurnScope) {
  const r = await goDatabaseCommand<{ state: string; token?: string; expiresAt?: number }>(
    binary,
    'tool-receipt',
    { ...scope, op: 'model-grant' },
  );
  if (r?.state === 'denied') throw new ForbiddenException('会话轮次或授权范围已变化');
  if (
    r?.state !== 'authorized' ||
    typeof r.token !== 'string' ||
    !/^[0-9a-f-]{36}$/.test(r.token) ||
    typeof r.expiresAt !== 'number' ||
    !Number.isSafeInteger(r.expiresAt) ||
    r.expiresAt <= Date.now()
  )
    throw new ServiceUnavailableException('模型调用授权已失效');
  return { token: r.token, expiresAt: r.expiresAt };
}
export function toolDigest(name: string, args: Record<string, unknown>): string {
  const text = JSON.stringify([name, args], (_key, v: unknown) =>
    v && typeof v === 'object' && !Array.isArray(v)
      ? Object.fromEntries(Object.entries(v).sort(([a], [b]) => (a < b ? -1 : a > b ? 1 : 0)))
      : v,
  );
  return createHash('sha256').update(text).digest('hex');
}
type Reply =
  | { state: 'claimed'; proposal: string }
  | { state: 'done'; text: string }
  | { state: 'running'; text?: string };

export async function toolReceipt(
  op: 'claim' | 'finish',
  p: ToolInvocation,
  text?: string,
): Promise<Reply> {
  const binary = process.env.VEYOPS_AGENT_GO_BINARY;
  if (!binary) throw new ServiceUnavailableException('Go Agent 程序未配置');
  const r = await goDatabaseCommand<Reply | { state: 'denied' | 'conflict' }>(
    binary,
    'tool-receipt',
    { ...p, op, text },
  );
  if (r?.state === 'denied') throw new ForbiddenException('当前权限无法读取此工具回执');
  if (r?.state === 'conflict') throw new ConflictException('工具调用标识已用于不同的请求或回执');
  if (r?.state === 'done' && typeof r.text === 'string') return r;
  if (
    op === 'claim' &&
    ((r?.state === 'claimed' && typeof r.proposal === 'string') ||
      (r?.state === 'running' && (r.text === undefined || typeof r.text === 'string')))
  )
    return r;
  throw new ServiceUnavailableException('工具回执暂时不可用，请核对会话记录');
}
