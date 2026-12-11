export interface AiWireMessage {
  role: 'system' | 'user' | 'assistant' | 'tool';
  content: string | null;
  tool_calls?: AiToolCall[];
  tool_call_id?: string;
}
export interface AiToolCall {
  id: string;
  type: 'function';
  function: { name: string; arguments: string };
}
export interface AiWireResponse {
  content: string | null;
  tool_calls?: AiToolCall[];
}
export interface AiConnection {
  baseUrl: string;
  model: string;
  apiKey: string;
  timeoutSeconds: number;
}
export interface AiCompletionOptions {
  signal?: AbortSignal;
  maxTokens?: number;
  maxResponseBytes?: number;
  requireTool?: boolean;
}

export interface ModelInvocation {
  version: 1;
  endpoint: string;
  connection: Omit<AiConnection, 'baseUrl'>;
  messages: AiWireMessage[];
  tools: unknown[];
  options: Omit<AiCompletionOptions, 'signal'>;
}

export type ModelReply = { version: 1; message: AiWireResponse } | { version: 1; error: string };
