import { spawn } from 'node:child_process';
import { isAbsolute } from 'node:path';
import type { SshTarget } from '../../infrastructure/ssh/ssh.service';

export type TargetGitSession = {
  target: SshTarget;
  credential: Record<string, string>;
  signal: AbortSignal;
};
export type TargetGitRequest = {
  action: 'resolve' | 'checkout' | 'file';
  mode: 'BRANCH' | 'TAG' | 'COMMIT';
  selected: string;
  eventRef?: string;
  eventSHA?: string;
  staging?: string;
  file?: string;
  full?: boolean;
};
export type TargetGitReceipt = {
  commitSha: string;
  branch?: string;
  tag?: string;
  eventPinned?: true;
  shallow: boolean;
  content?: string;
};

export async function targetGit(
  session: TargetGitSession,
  request: TargetGitRequest,
  repo: { url: string; username?: string; password?: string },
): Promise<TargetGitReceipt> {
  const binary = process.env.VEYOPS_TARGET_GIT_GO_BINARY;
  if (!binary || !isAbsolute(binary)) throw Error('目标 Git 程序需要绝对路径');
  session.signal.throwIfAborted();
  const child = spawn(binary, ['target-git'], {
    signal: session.signal,
    windowsHide: true,
    stdio: ['pipe', 'pipe', 'ignore'],
  });
  const done = new Promise<number | null>((resolve, reject) => {
    child.once('error', reject);
    child.once('close', resolve);
  });
  child.stdin.on('error', () => {});
  const { target, credential } = session;
  child.stdin.end(JSON.stringify({ ...request, ...repo, target, credential }));
  const limit = request.action === 'file' ? 90 * 1024 : 16384;
  let output = '';
  child.stdout.setEncoding('utf8');
  child.stdout.on('data', (chunk: string) => {
    if (output.length <= limit) output += chunk;
    if (output.length > limit) child.kill();
  });
  if ((await done) !== 0 || output.length > limit)
    throw Error('目标服务器无法核实仓库、凭据或固定提交');
  const receipt = JSON.parse(output) as TargetGitReceipt;
  if (
    !/^(?:[a-f0-9]{40}|[a-f0-9]{64})$/.test(receipt.commitSha) ||
    typeof receipt.shallow !== 'boolean'
  )
    throw Error('目标 Git 回执无效');
  return receipt;
}
