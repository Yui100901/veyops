import {
  BadGatewayException,
  BadRequestException,
  Injectable,
  ServiceUnavailableException,
} from '@nestjs/common';
import { fork } from 'node:child_process';
import { randomUUID } from 'node:crypto';
import { join } from 'node:path';
import type {
  AiCompletionOptions,
  AiWireMessage,
  AiWireResponse,
  ModelInput,
  AgentModelOptions,
  WireOptions,
  ModelReply,
} from '../../../../agent/protocol';
export type { AiToolCall, AiWireMessage, AiWireResponse } from '../../../../agent/protocol';

export interface AiConnection {
  baseUrl: string;
  model: string;
  apiKey: string;
  timeoutSeconds: number;
}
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

async function providerCandidate(
  endpoint: string,
  connection: AiConnection,
  messages: AiWireMessage[],
  tools: unknown[],
  options: AiCompletionOptions,
  wire: WireOptions,
  signal: AbortSignal,
): Promise<unknown> {
  // Only model formatting options may cross this boundary. URL, credentials,
  // prompt, model, tool definitions and limits are fixed by this invocation.
  if (
    !wire ||
    Object.keys(wire).some(
      (k) => !['thinking', 'tool_choice', 'parallel_tool_calls'].includes(k),
    ) ||
    (wire.thinking !== undefined &&
      (wire.thinking?.type !== 'disabled' || Object.keys(wire.thinking).length !== 1)) ||
    wire.tool_choice !== (tools.length ? (options.requireTool ? 'required' : 'auto') : undefined) ||
    wire.parallel_tool_calls !== (tools.length && options.requireTool ? false : undefined)
  )
    throw protocolError();
  const response = await fetch(endpoint, {
    method: 'POST',
    redirect: 'error',
    signal,
    headers: { 'Content-Type': 'application/json', Authorization: `Bearer ${connection.apiKey}` },
    body: JSON.stringify({
      model: connection.model,
      messages,
      stream: false,
      max_tokens: options.maxTokens ?? 4096,
      ...wire,
      ...(tools.length && { tools }),
    }),
  });
  if (!response.ok) {
    await response.body?.cancel();
    throw new BadGatewayException(
      `AI 服务请求失败（HTTP ${response.status}），请检查模型、额度及配置`,
    );
  }
  const limit = options.maxResponseBytes ?? 2 * 1024 * 1024;
  if (Number(response.headers.get('content-length')) > limit) {
    await response.body?.cancel();
    throw new BadGatewayException('AI 响应超过大小限制');
  }
  const reader = response.body?.getReader();
  if (!reader) throw new BadGatewayException('AI 服务返回空响应');
  const parts: Uint8Array[] = [];
  let bytes = 0;
  for (;;) {
    const { done, value } = await reader.read();
    if (done) break;
    bytes += value.length;
    if (bytes > limit) {
      await reader.cancel();
      throw new BadGatewayException('AI 响应超过大小限制');
    }
    parts.push(value);
  }
  const message = JSON.parse(Buffer.concat(parts).toString('utf8'))?.choices?.[0]?.message;
  if (!message || typeof message !== 'object') return null;
  // Upstream bodies can echo their Authorization header. Project only wire fields
  // and remove the provider secret before anything crosses the child boundary.
  const content =
    typeof message.content === 'string' && connection.apiKey
      ? message.content.split(connection.apiKey).join('[REDACTED]')
      : message.content;
  const calls: unknown = message.tool_calls;
  if (calls != null && (!Array.isArray(calls) || calls.length > 8))
    throw new BadGatewayException('AI 工具调用格式无效或超过限制');
  function field(value: unknown): string | undefined {
    if (typeof value !== 'string') return undefined;
    if (connection.apiKey && value.includes(connection.apiKey))
      throw new BadGatewayException('AI 工具调用包含 Provider 凭据');
    return value;
  }
  return {
    content: typeof content === 'string' || content === null ? content : undefined,
    tool_calls: Array.isArray(calls)
      ? calls.map((call) => {
          const args = field(call?.function?.arguments);
          if (args && connection.apiKey) {
            // JSON escapes in the argument string can encode the same secret.
            try {
              JSON.parse(args, (key, value: unknown) => {
                field(key);
                field(value);
                return value;
              });
            } catch (error) {
              if (!(error instanceof SyntaxError)) throw error;
            }
          }
          return {
            id: field(call?.id),
            type: field(call?.type),
            function: { name: field(call?.function?.name), arguments: args },
          };
        })
      : undefined,
  };
}

const protocolError = () =>
  new BadGatewayException('AI Agent 协议不匹配，请使用同一版本的 API 和 Agent');
type ModelGrant = { token: string; expiresAt: number };
function requestModel(
  signal: AbortSignal,
  grant: ModelGrant,
  options: AgentModelOptions,
  request: (signal: AbortSignal, wire: WireOptions) => Promise<unknown>,
): Promise<AiWireResponse> {
  if (signal.aborted) return Promise.reject(unavailable());
  return new Promise((resolve, reject) => {
    const env = process.env.SystemRoot ? { SystemRoot: process.env.SystemRoot } : {};
    const child = fork(workerEntry, [], {
      cwd: join(__dirname, '../../../../agent/dist'),
      env,
      execArgv: [],
      stdio: ['ignore', 'ignore', 'ignore', 'ipc'],
      windowsHide: true,
    });
    const { token } = grant;
    const upstream = new AbortController();
    let phase: 'ready' | 'fetching' | 'sent' | 'closed' = 'ready';
    function close() {
      phase = 'closed';
      signal.removeEventListener('abort', abort);
      upstream.abort();
      child.kill();
    }
    function fail(error: BadGatewayException) {
      if (phase === 'closed') return;
      close();
      reject(error);
    }
    function abort() {
      fail(unavailable());
    }
    function send(message: ModelInput) {
      if (!child.connected) {
        abort();
        return;
      }
      child.send(message, (error) => {
        if (error) abort();
      });
    }
    signal.addEventListener('abort', abort, { once: true });
    child.once('exit', abort);
    child.once('error', abort);
    child.once('disconnect', abort);
    child.on('message', (reply: ModelReply) => {
      if (phase === 'closed') return;
      if (reply?.version !== 2 || reply.token !== token) {
        fail(protocolError());
        return;
      }
      if (reply.type === 'request' && phase === 'ready') {
        if (Date.now() >= grant.expiresAt) {
          fail(new BadGatewayException('模型调用授权已过期'));
          return;
        }
        phase = 'fetching';
        void request(upstream.signal, reply.options)
          .then((candidate) => {
            if (phase !== 'fetching') return;
            phase = 'sent';
            send({ version: 2, token, type: 'response', candidate });
          })
          .catch((error) => fail(error instanceof BadGatewayException ? error : unavailable()));
      } else if (reply.type === 'result' && phase === 'sent' && reply.message) {
        close();
        resolve(reply.message);
      } else if (reply.type === 'error' && phase === 'sent') {
        fail(
          reply.code === 'format'
            ? new BadGatewayException('AI 响应不符合 OpenAI 兼容格式')
            : reply.code === 'tools'
              ? new BadGatewayException('AI 工具调用格式无效或超过限制')
              : protocolError(),
        );
      } else fail(protocolError());
    });
    send({ version: 2, token, type: 'invoke', options });
  });
}

@Injectable()
export class OpenAiCompatibleService {
  async complete(
    connection: AiConnection,
    messages: AiWireMessage[],
    tools: unknown[] = [],
    options: AiCompletionOptions & { authorize?: () => Promise<ModelGrant> } = {},
  ): Promise<AiWireResponse> {
    if (process.env.VEYOPS_AI_AGENT_ENABLED === 'false') {
      throw new ServiceUnavailableException('AI 助手已停用');
    }
    const endpoint = completionUrl(connection.baseUrl);
    const { signal, authorize, ...limits } = options;
    const timeout = AbortSignal.timeout(Math.ceil(connection.timeoutSeconds * 1000));
    const grant = authorize
      ? await authorize()
      : { token: randomUUID(), expiresAt: Date.now() + 15_000 };
    const message = await requestModel(
      signal ? AbortSignal.any([signal, timeout]) : timeout,
      grant,
      {
        providerHost: new URL(endpoint).hostname,
        hasTools: tools.length > 0,
        requireTool: !!limits.requireTool,
      },
      (upstream, wire) =>
        providerCandidate(endpoint, connection, messages, tools, limits, wire, upstream),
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
