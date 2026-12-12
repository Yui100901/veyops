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
export interface AiCompletionOptions {
  signal?: AbortSignal;
  maxTokens?: number;
  maxResponseBytes?: number;
  requireTool?: boolean;
}

// A private channel belongs to one completion. Only the API resolves a provider and
// sends credentials. The scoped token expires with the request or the IPC connection.
type ModelEnvelope = { version: 2; token: string };
export interface AgentModelOptions {
  providerHost: string;
  hasTools: boolean;
  requireTool: boolean;
}
export interface WireOptions {
  thinking?: { type: 'disabled' };
  tool_choice?: 'required' | 'auto';
  parallel_tool_calls?: false;
}
export type ModelInput = ModelEnvelope &
  ({ type: 'invoke'; options: AgentModelOptions } | { type: 'response'; candidate: unknown });
export type ModelReply = ModelEnvelope &
  (
    | { type: 'request'; options: WireOptions }
    | { type: 'result'; message: AiWireResponse }
    | { type: 'error'; code: 'format' | 'tools' | 'protocol' }
  );
