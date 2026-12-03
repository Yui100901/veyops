import type {
  AiWireMessage,
  AiWireResponse,
} from '../../infrastructure/ai-provider/openai-compatible.service';

/** The outer conversation model delegates to a specific tool, then echoes the result for assertions. */
export function agentToolTurn(messages: AiWireMessage[], name: string): AiWireResponse {
  const last = messages.at(-1);
  if (last?.role === 'tool') return { content: last.content };
  if (last?.role !== 'user' || !last.content) throw new Error('Expected a user message');
  return {
    content: null,
    tool_calls: [
      { type: 'function', id: 'fixture-call', function: { name, arguments: last.content } },
    ],
  };
}
