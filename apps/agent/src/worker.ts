import type { ModelInvocation, ModelReply } from '../protocol';
import { completeModel, ModelFailure } from './model';

// Each fork owns one completion. Losing the parent closes the upstream request.
if (process.send) {
  process.once('disconnect', () => process.exit(0));
  process.once('message', async (request: ModelInvocation) => {
    let reply: ModelReply;
    try {
      if (request?.version !== 1) throw new ModelFailure('不支持的 AI 模型协议版本');
      reply = { version: 1, message: await completeModel(request) };
    } catch (error) {
      reply = {
        version: 1,
        error:
          error instanceof ModelFailure ? error.message : 'AI 服务连接失败或超时，请检查配置后重试',
      };
    }
    if (process.connected) process.send!(reply, () => process.exit(0));
  });
} else {
  process.exitCode = 1;
}
