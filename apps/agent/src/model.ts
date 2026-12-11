import type { AiWireResponse, AgentModelOptions, WireOptions } from '../protocol';

export function wireOptions(input: AgentModelOptions): WireOptions {
  return {
    ...(input.providerHost === 'api.deepseek.com' && { thinking: { type: 'disabled' } }),
    ...(input.hasTools && {
      tool_choice: input.requireTool ? 'required' : 'auto',
      ...(input.requireTool && { parallel_tool_calls: false }),
    }),
  };
}
export function modelReply(
  value: unknown,
): { message: AiWireResponse } | { code: 'format' | 'tools' } {
  const message = value as Partial<AiWireResponse> | null;
  if (
    !message ||
    (typeof message.content !== 'string' &&
      message.content !== null &&
      !Array.isArray(message.tool_calls))
  )
    return { code: 'format' };
  const calls = message.tool_calls;
  if (
    calls &&
    (!Array.isArray(calls) ||
      calls.length > 8 ||
      calls.some(
        (tool) =>
          typeof tool?.id !== 'string' ||
          !tool.id ||
          tool.type !== 'function' ||
          typeof tool.function?.name !== 'string' ||
          typeof tool.function.arguments !== 'string' ||
          tool.function.arguments.length > 65536,
      ))
  )
    return { code: 'tools' };
  return {
    message: {
      content: typeof message.content === 'string' ? message.content : null,
      ...(calls && {
        tool_calls: calls.map(({ id, type, function: { name, arguments: args } }) => ({
          id,
          type,
          function: { name, arguments: args },
        })),
      }),
    },
  };
}
