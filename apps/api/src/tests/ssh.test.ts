import 'reflect-metadata';
import assert from 'node:assert/strict';
import { after, before, test } from 'node:test';
import { createHash, generateKeyPairSync } from 'node:crypto';
import { AddressInfo, createServer } from 'node:net';
import { Server, Connection, utils } from 'ssh2';
import {
  SshExecutionError,
  SshHostKeyMismatchError,
  SshService,
  SshTarget,
} from '../infrastructure/ssh/ssh.service';
import { CredentialsService } from '../modules/credentials/credentials.service';
import { MultiTargetExecutor } from '../infrastructure/ssh/multi-target.executor';
import type { TaskExecutionContext, TaskStatus } from '../modules/tasks/tasks.types';

const password = 'ssh-test-secret-value';
const envSecret = "graph-secret' with spaces\nand newline";
const hostKey = generateKeyPairSync('rsa', {
  modulusLength: 2048,
  privateKeyEncoding: { type: 'pkcs1', format: 'pem' },
  publicKeyEncoding: { type: 'spki', format: 'pem' },
}).privateKey;
const parsed = utils.parseKey(hostKey);
if (parsed instanceof Error) throw parsed;
const clientKey = generateKeyPairSync('rsa', {
  modulusLength: 2048,
  privateKeyEncoding: { type: 'pkcs1', format: 'pem' },
  publicKeyEncoding: { type: 'spki', format: 'pem' },
}).privateKey;
const parsedClientKey = utils.parseKey(clientKey);
if (parsedClientKey instanceof Error) throw parsedClientKey;
const fingerprint = `SHA256:${createHash('sha256').update(parsed.getPublicSSH()).digest('base64').replace(/=+$/, '')}`;
const connections = new Set<Connection>();
let target: SshTarget;
let authenticationRequests = 0;
const server = new Server({ hostKeys: [hostKey] }, (connection) => {
  connections.add(connection);
  connection.on('close', () => connections.delete(connection));
  connection.on('error', () => undefined);
  connection.on('authentication', (ctx) => {
    authenticationRequests++;
    if (ctx.username === 'wait-auth') return;
    if (ctx.method === 'password' && ctx.username === 'ops' && ctx.password === password)
      ctx.accept();
    else if (
      ctx.method === 'publickey' &&
      ctx.username === 'ops' &&
      ctx.key.data.equals(parsedClientKey.getPublicSSH()) &&
      (!ctx.signature ||
        (ctx.blob && parsedClientKey.verify(ctx.blob, ctx.signature, ctx.hashAlgo) === true))
    )
      ctx.accept();
    else ctx.reject();
  });
  connection.on('ready', () =>
    connection.on('session', (accept) => {
      const session = accept();
      session.on('pty', (approvePty) => approvePty?.());
      session.on('exec', (acceptCommand, _reject, info) => {
        const stream = acceptCommand();
        stream.on('error', () => undefined);
        if (info.command === 'wait') return;
        if (info.command.endsWith('\ninteractive-fixture')) {
          let input = '';
          stream.write('ready> ');
          stream.on('data', (chunk: Buffer) => {
            input += chunk.toString();
            if (!input.endsWith('\n')) return;
            stream.write(`response:${input}`);
            stream.exit(0);
            stream.end();
          });
          return;
        }
        if (info.command === 'private-stdin-fixture') {
          const checksum = createHash('sha256');
          stream.on('data', (chunk: Buffer) => checksum.update(chunk));
          stream.on('end', () => {
            stream.write(checksum.digest('hex'));
            stream.exit(0);
            stream.end();
          });
          return;
        }
        if (info.command === 'missing-exit-status') {
          stream.close();
          return;
        }
        if (info.command === 'nonzero') {
          stream.stderr.write('expected error');
          stream.exit(7);
          stream.end();
          return;
        }
        if (info.command === 'compose-image-receipt') {
          stream.write('branchpair/de');
          stream.stderr.write('snapshot for dev\n');
          setTimeout(() => {
            stream.write('v:fixed\n');
            stream.exit(0);
            stream.end();
          }, 10);
          return;
        }
        if (info.command.endsWith('\ncheck-graph-environment')) {
          let input = '';
          stream.on('data', (chunk: Buffer) => {
            input += chunk.toString();
          });
          stream.on('end', () => {
            if (
              info.command !== '. /dev/stdin || exit $?\ncheck-graph-environment' ||
              !input.includes("export VEYOPS_PROJECT_ID='project-id'\n") ||
              !input.includes(
                "export GRAPH_SECRET='graph-secret'\"'\"' with spaces\nand newline'\n",
              )
            ) {
              stream.exit(2);
              stream.end();
              return;
            }
            stream.write(`stdout ${envSecret.slice(0, 12)}`);
            stream.stderr.write(
              `trace $'graph-secret\\' with spaces\\nand newline'\nstderr ${envSecret}\n`,
            );
            setTimeout(() => {
              stream.write(`${envSecret.slice(12)}\n`);
              stream.exit(0);
              stream.end();
            }, 10);
          });
          return;
        }
        stream.write(`first ${password.slice(0, 8)}`);
        setTimeout(() => {
          stream.write(`${password.slice(8)} last\n`);
          stream.exit(0);
          stream.end();
        }, 10);
      });
    }),
  );
});
before(async () => {
  await new Promise<void>((resolve, reject) => {
    server.once('error', reject);
    server.listen(0, '127.0.0.1', resolve);
  });
  target = {
    id: 'test',
    name: 'local-test-ssh',
    host: '127.0.0.1',
    port: (server.address() as AddressInfo).port,
    username: 'ops',
    credentialId: 'test-credential',
    hostKeyFingerprint: fingerprint,
  };
});
after(async () => {
  for (const connection of connections) connection.end();
  await new Promise<void>((resolve) => server.close(() => resolve()));
});
const service = (secret = password) =>
  new SshService({ decrypt: async () => ({ password: secret }) } as unknown as CredentialsService);

test('SSH injects scoped variables and redacts multiline environment secrets on both streams', async () => {
  const ssh = new SshService({
    decrypt: async (id: string) => (id === 'env-credential' ? { value: envSecret } : { password }),
  } as unknown as CredentialsService);
  const logs = { stdout: '', stderr: '' };
  const result = await ssh.execute(target, 'check-graph-environment', {
    timeout: 5,
    variables: {
      variables: { VEYOPS_PROJECT_ID: 'project-id' },
      secretVariables: { GRAPH_SECRET: 'env-credential' },
    },
    onData: (log, stream) => {
      logs[stream] += log;
    },
  });
  assert.equal(result.exitCode, 0);
  assert.deepEqual(logs, {
    stdout: 'stdout [REDACTED]\n',
    stderr: "trace $'[REDACTED]'\nstderr [REDACTED]\n",
  });
});

test('verified SSH delivers private binary stdin, including EOF, over a noninteractive channel', async () => {
  const input = Buffer.from('多字节配置、换行和引号"\n'.repeat(6000));
  const result = await service().execute(target, 'private-stdin-fixture', {
    timeout: 5,
    stdin: input,
    captureStdout: true,
  });
  assert.equal(result.stdout, createHash('sha256').update(input).digest('hex'));
  assert.equal(result.exitCode, 0);
});

test('real SSH host-key probe stops before authentication and never loads a credential', async () => {
  const requestsBefore = authenticationRequests;
  const ssh = new SshService({
    decrypt: async () => {
      throw new Error('Host-key discovery must not decrypt credentials');
    },
  } as unknown as CredentialsService);
  assert.deepEqual(await ssh.inspectHostKey({ host: target.host, port: target.port }), {
    algorithm: 'ssh-rsa',
    fingerprint,
  });
  assert.equal(authenticationRequests, requestsBefore);
});

test('real SSH connection validates host key, authenticates and redacts streamed credentials', async () => {
  let output = '';
  const result = await service().execute(target, 'inspect', {
    timeout: 5,
    onData: (text) => {
      output += text;
    },
  });
  assert.equal(result.exitCode, 0);
  assert.equal(output, 'first [REDACTED] last\n');
  assert.equal(output.includes(password), false);
});
test('SSH capture preserves Compose identity while visible output redacts overlapping values', async () => {
  const logs = { stdout: '', stderr: '' };
  const result = await service().execute(target, 'compose-image-receipt', {
    timeout: 5,
    secrets: ['dev'],
    captureStdout: true,
    onData: (log, stream) => {
      logs[stream] += log;
    },
  });
  assert.equal(result.exitCode, 0);
  assert.equal(result.stdout, 'branchpair/dev:fixed\n');
  assert.deepEqual(logs, {
    stdout: 'branchpair/[REDACTED]:fixed\n',
    stderr: 'snapshot for [REDACTED]\n',
  });
  const normal = await service().execute(target, 'compose-image-receipt', { timeout: 5 });
  assert.ok(!Object.hasOwn(normal, 'stdout'));
});
test('real SSH rejects a changed host key and a wrong password', async () => {
  const requestsBefore = authenticationRequests;
  await assert.rejects(
    service().execute({ ...target, hostKeyFingerprint: '0'.repeat(64) }, 'inspect', { timeout: 5 }),
    SshHostKeyMismatchError,
  );
  assert.equal(authenticationRequests, requestsBefore);
  await assert.rejects(
    service('incorrect').execute(target, 'inspect', { timeout: 5 }),
    (error: unknown) => error instanceof SshExecutionError && error.phase === 'AUTHENTICATION',
  );
});
test('real SSH exposes independent command exit codes', async () => {
  const result = await service().execute(target, 'nonzero', { timeout: 5 });
  assert.equal(result.exitCode, 7);
});

test('a real SSH PTY accepts stdin and streams the remote response without closing early', async () => {
  let output = '';
  const result = await service().execute(target, 'interactive-fixture', {
    timeout: 3,
    onData: (text) => { output += text; },
    interactiveInput: async (write) => { await write('hello target\n'); },
  });
  assert.equal(result.exitCode, 0);
  assert.match(output, /ready> response:hello target/);
});
test('real SSH treats a channel close without exit status as an uncertain result', async () => {
  await assert.rejects(
    service().execute(target, 'missing-exit-status', { timeout: 5 }),
    (error: unknown) => error instanceof SshExecutionError && error.kind === 'NEEDS_ATTENTION',
  );
});
test('real SSH authenticates with a private key and rejects an unreachable endpoint', async () => {
  const ssh = new SshService({
    decrypt: async () => ({ privateKey: clientKey }),
  } as unknown as CredentialsService);
  assert.equal((await ssh.execute(target, 'nonzero', { timeout: 5 })).exitCode, 7);

  const unused = createServer();
  const port = await new Promise<number>((resolve) =>
    unused.listen(0, '127.0.0.1', () => {
      resolve((unused.address() as AddressInfo).port);
    }),
  );
  await new Promise<void>((resolve) => unused.close(() => resolve()));
  await assert.rejects(
    ssh.execute({ ...target, port }, 'inspect', { timeout: 3 }),
    (error: unknown) => error instanceof SshExecutionError && error.phase === 'CONNECTION',
  );
});

test('five SSH targets run concurrently or in order and respect both failure policies', async () => {
  const ssh = service();
  const targets = Array.from({ length: 5 }, (_, index) => ({ ...target, id: String(index) }));
  const executor = new MultiTargetExecutor({
    execute: (selected, _command, options) =>
      ssh.execute(selected, selected.id === '1' ? 'nonzero' : 'inspect', options),
  } as SshService);
  for (const [strategy, failurePolicy, expected] of [
    ['PARALLEL', 'CONTINUE', ['0', '1', '2', '3', '4']],
    ['SEQUENTIAL', 'CONTINUE', ['0', '1', '2', '3', '4']],
    ['SEQUENTIAL', 'STOP', ['0', '1']],
  ] as const) {
    const started: string[] = [];
    const outcomes = new Map<string, TaskStatus>();
    let active = 0,
      peak = 0;
    const context: TaskExecutionContext = {
      signal: new AbortController().signal,
      log: () => undefined,
      startTarget: async (id) => {
        started.push(id);
        peak = Math.max(peak, ++active);
        return id;
      },
      finishTarget: async (id, status) => {
        active--;
        outcomes.set(id, status);
      },
      startStep: async (id) => id,
      finishStep: async () => undefined,
    };
    await executor.execute(
      {
        id: 'test',
        type: 'COMMAND',
        name: 'batch',
        payload: {
          targets,
          steps: [{ name: 'test', command: 'fixture' }],
          strategy,
          maxParallel: 5,
          failurePolicy,
          timeout: 5,
        },
      },
      context,
    );
    assert.deepEqual(started, expected);
    assert.equal(peak, strategy === 'PARALLEL' ? 5 : 1);
    assert.equal(outcomes.get('1'), 'FAILED');
    assert.equal(outcomes.get('0'), 'SUCCESS');
  }
});
test('real SSH timeout and user cancellation close the command channel', async () => {
  await assert.rejects(
    service().execute({ ...target, username: 'wait-auth' }, 'wait', { timeout: 0.5 }),
    (error: unknown) =>
      error instanceof SshExecutionError && error.kind === 'TIMED_OUT' && error.phase === 'CONNECTION',
  );
  await assert.rejects(
    service().execute(target, 'wait', { timeout: 2.5 }),
    (error: unknown) =>
      error instanceof SshExecutionError && error.kind === 'TIMED_OUT' && error.phase === 'DISPATCHED',
  );
  const controller = new AbortController();
  const promise = service().execute(target, 'wait', { timeout: 5, signal: controller.signal });
  setTimeout(() => controller.abort(), 150);
  await assert.rejects(
    promise,
    (error: unknown) => error instanceof SshExecutionError && error.kind === 'CANCELLED',
  );
});
test('a failing log sink fails the SSH task safely instead of throwing from an event callback', async () => {
  await assert.rejects(
    service().execute(target, 'inspect', {
      timeout: 5,
      onData: () => {
        throw new Error('disk full');
      },
    }),
    (error: unknown) => error instanceof SshExecutionError && error.kind === 'NEEDS_ATTENTION',
  );
});
