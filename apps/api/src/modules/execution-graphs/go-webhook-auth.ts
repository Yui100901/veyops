import { ServiceUnavailableException } from '@nestjs/common';
import { execFile } from 'node:child_process';
import { isAbsolute } from 'node:path';
import type { WebhookRequest } from './graph-trigger-source';
import type { GraphWebhookProtocol } from './graph-trigger.dto';

let active = 0;
export async function verifyGraphWebhook(
  binary: string,
  request: WebhookRequest,
  protocol: GraphWebhookProtocol,
  secret: string,
) {
  if (!isAbsolute(binary) || active >= 8)
    throw new ServiceUnavailableException('Webhook 验签暂不可用');
  const { raw, authorization, timestamp, eventId, signature, giteaSignature } = request;
  if (!raw || raw.length > (protocol === 'SIGNED' ? 8192 : 1024 * 1024)) return false;
  const line =
    JSON.stringify({
      protocol,
      secret,
      authorization,
      timestamp,
      eventId,
      signature,
      giteaSignature,
    }) + '\n';
  if (Buffer.byteLength(line) > 256 * 1024) return false;
  active++;
  try {
    return await new Promise<boolean>((accept, reject) => {
      const child = execFile(
        binary,
        ['verify-graph-webhook'],
        { env: {}, timeout: 5000, killSignal: 'SIGKILL', maxBuffer: 128 },
        (err, out) => {
          if (err || !['true\n', 'false\n'].includes(out))
            reject(new ServiceUnavailableException('Webhook 验签暂不可用'));
          else accept(out === 'true\n');
        },
      );
      child.stdin?.on('error', () => {});
      child.stdin?.write(line);
      child.stdin?.end(raw);
    });
  } finally {
    active--;
  }
}
