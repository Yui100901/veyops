import {
  BadGatewayException,
  BadRequestException,
  Injectable,
  ServiceUnavailableException,
} from '@nestjs/common';
import { fork } from 'node:child_process';
import { join } from 'node:path';
import type {
  AiCompletionOptions,
  AiConnection,
  AiWireMessage,
  AiWireResponse,
  ModelInvocation,
  ModelReply,
} from '../../../../agent/protocol';
export type {
  AiConnection,
  AiToolCall,
  AiWireMessage,
  AiWireResponse,
} from '../../../../agent/protocol';

export function completionUrl(base: string): string {
  let url: URL;
  try {
    url = new URL(base);
  } catch {
    throw new BadRequestException('AI Base URL 无效');
  }
  const local = ['localhost', '127.0.0.1', '[::1]'].includes(url.hostname);
  if (url.username || url.password || url.search || url.hash)
    throw new BadRequestException('AI Base URL 不得包含凭据、查询参数或片段');
  const endpoint = url.href.replace(/\/+$/, '');
  const privateIp =
    /^(?:10\.\d+\.\d+\.\d+|172\.(?:1[6-9]|2\d|3[01])\.\d+\.\d+|192\.168\.\d+\.\d+)$/.test(
      url.hostname,
    );
  const allowedHttp =
    privateIp &&
    (process.env.VEYOPS_AI_HTTP_ENDPOINTS ?? '')
      .split(',')
      .some((entry) => entry.trim().replace(/\/+$/, '') === endpoint);
  if (url.protocol !== 'https:' && !(url.protocol === 'http:' && (local || allowedHttp)))
    throw new BadRequestException('AI Base URL 必须使用 HTTPS，或为已放行的内网 HTTP 地址');
  return endpoint + '/chat/completions';
}
export function sanitizeAiText(text: string, secrets: string[] = []): string {
  let output = text;
  for (const secret of secrets.filter(Boolean).sort((a, b) => b.length - a.length))
    output = output.split(secret).join('[REDACTED]');
  return output
    .replace(/\bsk-[A-Za-z0-9_-]{12,}\b/g, '[REDACTED]')
    .replace(
      /((?:api[_-]?key|password|access[_-]?token|api[_-]?secret)\s*[=:]\s*)[^\s,;"'}]+/gi,
      '$1[REDACTED]',
    )
    .replace(/(https?:\/\/)[^\s/@]+:[^\s/@]+@/gi, '$1[REDACTED]@');
}

const workerEntry = join(__dirname, '../../../../agent/dist/worker.js');
const unavailable = () => new BadGatewayException('AI 服务连接失败或超时，请检查配置后重试');

function requestModel(input: ModelInvocation, signal: AbortSignal): Promise<AiWireResponse> {
  if (signal.aborted) return Promise.reject(unavailable());
  return new Promise((resolve, reject) => {
    // Carry trust-store configuration only. In particular, do not inherit database
    // credentials, the platform encryption key or Node preload/debug options.
    const env: NodeJS.ProcessEnv = {};
    for (const key of ['SystemRoot', 'NODE_EXTRA_CA_CERTS', 'SSL_CERT_FILE', 'SSL_CERT_DIR']) {
      if (process.env[key]) env[key] = process.env[key];
    }
    const child = fork(workerEntry, [], {
      cwd: join(__dirname, '../../../../agent/dist'),
      env,
      execArgv: [],
      stdio: ['ignore', 'ignore', 'ignore', 'ipc'],
      windowsHide: true,
    });
    const abort = () => {
      child.kill();
      reject(unavailable());
    };
    signal.addEventListener('abort', abort, { once: true });
    child.once('exit', () => {
      signal.removeEventListener('abort', abort);
      reject(unavailable());
    });
    child.once('error', () => {
      signal.removeEventListener('abort', abort);
      abort();
    });
    child.once('message', (reply: ModelReply) => {
      if (reply?.version !== 1) reject(unavailable());
      else if ('error' in reply) reject(new BadGatewayException(reply.error));
      else if (reply.message) resolve(reply.message);
      else reject(unavailable());
      child.kill();
    });
    child.send(input, (error) => {
      if (error) abort();
    });
  });
}

@Injectable()
export class OpenAiCompatibleService {
  async complete(
    connection: AiConnection,
    messages: AiWireMessage[],
    tools: unknown[] = [],
    options: AiCompletionOptions = {},
  ): Promise<AiWireResponse> {
    if (process.env.VEYOPS_AI_AGENT_ENABLED === 'false') {
      throw new ServiceUnavailableException('AI 助手已停用');
    }
    const endpoint = completionUrl(connection.baseUrl);
    const { signal, ...limits } = options;
    const timeout = AbortSignal.timeout(Math.ceil(connection.timeoutSeconds * 1000));
    const message = await requestModel(
      {
        version: 1,
        endpoint,
        connection: {
          model: connection.model,
          apiKey: connection.apiKey,
          timeoutSeconds: connection.timeoutSeconds,
        },
        messages,
        tools,
        options: limits,
      },
      signal ? AbortSignal.any([signal, timeout]) : timeout,
    );
    return {
      ...message,
      content:
        typeof message.content === 'string'
          ? sanitizeAiText(message.content, [connection.apiKey])
          : null,
    };
  }
}
