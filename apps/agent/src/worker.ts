import { createInterface } from 'node:readline';
import type { ModelInput, ModelReply } from '../protocol';
import { modelReply, wireOptions } from './model';

let token: string | undefined;
function handle(request: ModelInput): ModelReply {
  if (
    request?.version !== 2 ||
    typeof request.token !== 'string' ||
    (token !== undefined && token !== request.token)
  ) {
    return { version: 2, token: token ?? '', type: 'error', code: 'protocol' };
  }
  if (request.type === 'invoke' && request.options && token === undefined) {
    token = request.token;
    return { version: 2, token, type: 'request', options: wireOptions(request.options) };
  }
  if (request.type === 'response' && token !== undefined) {
    const result = modelReply(request.candidate);
    return 'message' in result
      ? { version: 2, token, type: 'result', message: result.message }
      : { version: 2, token, type: 'error', code: result.code };
  }
  return { version: 2, token: request.token, type: 'error', code: 'protocol' };
}

if (process.send) {
  process.once('disconnect', () => process.exit(0));
  process.on('message', (message: ModelInput) => {
    const reply = handle(message);
    if (process.connected)
      process.send!(reply, () => {
        if (reply.type !== 'request') process.exit(0);
      });
  });
} else if (process.argv[2] === '--stdio') {
  const input = createInterface({ input: process.stdin, crlfDelay: Infinity });
  input.on('line', (line: string) => {
    try {
      const reply = handle(JSON.parse(line));
      process.stdout.write(JSON.stringify(reply) + '\n', () => {
        if (reply.type !== 'request') process.exit(0);
      });
    } catch {
      process.exit(1);
    }
  });
}
