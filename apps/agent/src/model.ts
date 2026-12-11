import type { ModelInvocation, AiWireResponse } from '../protocol';

export class ModelFailure extends Error {}

export async function completeModel({
  endpoint,
  connection,
  messages,
  tools,
  options,
}: ModelInvocation): Promise<AiWireResponse> {
  const maxBytes = options.maxResponseBytes ?? 2 * 1024 * 1024;
  const timeout = AbortSignal.timeout(Math.ceil(connection.timeoutSeconds * 1000));
  const response = await fetch(endpoint, {
    method: 'POST',
    redirect: 'error',
    signal: timeout,
    headers: {
      'Content-Type': 'application/json',
      Authorization: `Bearer ${connection.apiKey}`,
    },
    body: JSON.stringify({
      model: connection.model,
      messages,
      stream: false,
      max_tokens: options.maxTokens ?? 4096,
      ...(new URL(endpoint).hostname === 'api.deepseek.com'
        ? { thinking: { type: 'disabled' } }
        : {}),
      ...(tools.length
        ? {
            tools,
            tool_choice: options.requireTool ? 'required' : 'auto',
            ...(options.requireTool && { parallel_tool_calls: false }),
          }
        : {}),
    }),
  });
  if (!response.ok) {
    await response.body?.cancel();
    throw new ModelFailure(`AI 服务请求失败（HTTP ${response.status}），请检查模型、额度及配置`);
  }
  if (Number(response.headers.get('content-length') || 0) > maxBytes) {
    await response.body?.cancel();
    throw new ModelFailure('AI 响应超过大小限制');
  }
  const reader = response.body?.getReader();
  if (!reader) throw new ModelFailure('AI 服务返回空响应');
  const parts: Uint8Array[] = [];
  let count = 0;
  while (true) {
    const { done, value } = await reader.read();
    if (done) break;
    count += value.length;
    if (count > maxBytes) {
      await reader.cancel();
      throw new ModelFailure('AI 响应超过大小限制');
    }
    parts.push(value);
  }
  const json = JSON.parse(Buffer.concat(parts).toString('utf8')) as {
    choices?: { message?: AiWireResponse }[];
  };
  const message = json.choices?.[0]?.message;
  if (
    !message ||
    (typeof message.content !== 'string' &&
      message.content !== null &&
      !Array.isArray(message.tool_calls))
  )
    throw new ModelFailure('AI 响应不符合 OpenAI 兼容格式');
  if (
    message.tool_calls &&
    (!Array.isArray(message.tool_calls) ||
      message.tool_calls.length > 8 ||
      message.tool_calls.some(
        (tool) =>
          !tool?.id ||
          tool.type !== 'function' ||
          typeof tool.function?.name !== 'string' ||
          typeof tool.function.arguments !== 'string' ||
          tool.function.arguments.length > 65536,
      ))
  )
    throw new ModelFailure('AI 工具调用格式无效或超过限制');
  // Do not expose or persist provider-specific reasoning fields.
  return {
    content: typeof message.content === 'string' ? message.content : null,
    ...(message.tool_calls ? { tool_calls: message.tool_calls } : {}),
  };
}
