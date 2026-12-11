import type { ModelInput, ModelReply } from '../protocol';
import { modelReply, wireOptions } from './model';

if (process.send) {
  process.once('disconnect', () => process.exit(0));
  let token: string | undefined;
  process.on('message', (request: ModelInput) => {
    let reply: ModelReply;
    if (
      request?.version !== 2 ||
      typeof request.token !== 'string' ||
      (token !== undefined && token !== request.token)
    ) {
      reply = { version: 2, token: token ?? '', type: 'error', code: 'protocol' };
    } else if (request.type === 'invoke' && request.options && token === undefined) {
      token = request.token;
      process.send!({
        version: 2,
        token,
        type: 'request',
        options: wireOptions(request.options),
      } satisfies ModelReply);
      return;
    } else if (request.type === 'response' && token !== undefined) {
      const result = modelReply(request.candidate);
      reply =
        'message' in result
          ? { version: 2, token, type: 'result', message: result.message }
          : { version: 2, token, type: 'error', code: result.code };
    } else {
      reply = { version: 2, token: request.token, type: 'error', code: 'protocol' };
    }
    if (process.connected) process.send!(reply, () => process.exit(0));
  });
} else {
  process.exitCode = 1;
}
