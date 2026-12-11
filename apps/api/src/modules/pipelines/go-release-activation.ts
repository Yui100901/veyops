import { spawn } from 'node:child_process';
import { isAbsolute } from 'node:path';
import {
  SshExecutionError,
  type SshService,
  type SshTarget,
} from '../../infrastructure/ssh/ssh.service';

export async function activateGoRelease(
  binary: string,
  ssh: SshService,
  target: SshTarget,
  root: string,
  owner: string,
  version: string,
  expected: string | null | undefined,
  taskSignal: AbortSignal,
  check = false,
) {
  if (!isAbsolute(binary)) throw new Error('发布程序需要使用绝对路径');
  const args = [check ? 'verify-release' : 'activate-release', root, owner, version];
  if (expected !== undefined) args.push(expected ?? '');
  const signal = AbortSignal.any([taskSignal, AbortSignal.timeout(30_000)]);
  await ssh
    .withSftpStream(
      target,
      { signal, timeout: 30 },
      (channel) =>
        new Promise<void>((resolve, reject) => {
          const child = spawn(binary, args, {
            signal,
            windowsHide: true,
            stdio: ['pipe', 'pipe', 'pipe'],
          });
          // This is an SFTP byte stream. No SSH credential or remote shell goes to the helper.
          channel.pipe(child.stdin);
          child.stdout.pipe(channel, { end: false });
          channel.once('close', () => child.stdin.destroy());
          channel.once('error', () => child.stdin.destroy());
          child.stdin.on('error', () => child.stdin.destroy());
          let detail = '';
          child.stderr.setEncoding('utf8');
          child.stderr.on('data', (text: string) => {
            detail = (detail + text).slice(0, 256);
          });
          child.once('error', reject);
          child.once('close', (code) =>
            code === 0
              ? resolve()
              : reject(
                  new SshExecutionError(
                    detail.trim() || '发布程序未确认版本',
                    check ? 'FAILED' : 'NEEDS_ATTENTION',
                  ),
                ),
          );
        }),
    )
    .catch((error) => {
      if (check || (error instanceof SshExecutionError && error.kind === 'NEEDS_ATTENTION'))
        throw error;
      // A stop command or Compose apply may already have changed the remote service.
      throw new SshExecutionError(
        '发布链接结果未确认，请核对目标服务和当前版本',
        'NEEDS_ATTENTION',
      );
    });
}
