import assert from 'node:assert/strict';
import { spawn } from 'node:child_process';
import { createHash, createHmac, randomBytes } from 'node:crypto';
import { link, mkdir, mkdtemp, readFile, readdir, rm, writeFile } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { dirname, join } from 'node:path';
import test from 'node:test';
import { ArtifactPhysicalService } from '../../modules/artifacts/artifact-physical.service';
import type { ServersService } from '../../modules/servers/servers.service';
import { transferArtifactDirect } from './direct-artifact-transfer';
import type { SshOptions, SshService, SshTarget } from './ssh.service';

const payload = randomBytes(180_000);
const digest = (data: Buffer) => createHash('sha256').update(data).digest('hex');
const receipt = { checksum: digest(payload), sizeBytes: payload.length };

function endpoint(id: string, path: string) {
  const target: SshTarget = {
    id,
    name: id,
    host: '127.0.0.1',
    port: 22,
    username: 'ops',
    credentialId: 'ssh-credential',
    hostKeyFingerprint: 'sha256-pinned',
  };
  return { target, path };
}

async function withPeers(
  run: (options: {
    source: ReturnType<typeof endpoint>;
    destination: ReturnType<typeof endpoint>;
    ssh: SshService;
    observed: { stages: string[]; keys: string[] };
    native: (path: string) => string;
  }) => Promise<void>,
  wrongKey = false,
) {
  const root = await mkdtemp(join(tmpdir(), 'veyops-direct-transport-'));
  try {
    const source = endpoint('producer', '/producer/private/artifact.tar.gz');
    const destination = endpoint('consumer', '/consumer/private/restore.tar.gz');
    const arrival = '/consumer/private/.arrival-aaaaaaaa';
    const staged = arrival + '/archive';
    const native = (path: string) => join(root, ...path.split('/').filter(Boolean));
    const observed = { stages: [] as string[], keys: [] as string[] };
    await mkdir(dirname(native(source.path)), { recursive: true });
    await mkdir(dirname(native(destination.path)), { recursive: true });
    await writeFile(native(source.path), payload);
    const ssh = {
      async execute(target: SshTarget, command: string, options: SshOptions) {
        observed.stages.push(command);
        if (command.includes('mktemp -d')) {
          assert.equal(target.id, 'consumer');
          await mkdir(native(arrival));
          options.onData?.(arrival + '\n', 'stdout');
        } else if (command.startsWith('node -e ')) {
          const match = /^node -e '([\s\S]*)' -- (receive|send) '([^']+)'$/.exec(command);
          assert.ok(match);
          const [, script, mode, file] = match;
          return new Promise((resolve, reject) => {
            const child = spawn(
              process.execPath,
              ['-e', script!.replaceAll(`'"'"'`, "'"), '--', mode!, native(file!)],
              { signal: options.signal, windowsHide: true, stdio: ['ignore', 'pipe', 'ignore'] },
            );
            child.stdout.on('data', (data) => options.onData?.(data.toString(), 'stdout'));
            child.once('error', reject);
            child.once('close', (exitCode) => resolve({ exitCode: exitCode ?? 1 }));
          });
        } else if (command.includes('ln -T')) {
          assert.equal(target.id, 'consumer');
          assert.equal(digest(await readFile(native(staged))), receipt.checksum);
          await link(native(staged), native(destination.path));
        } else if (command.includes('.direct-send.json')) {
          await rm(native('/producer/private/.direct-send.json'), { force: true });
        } else if (command.includes('rmdir --')) {
          await rm(native(arrival), { recursive: true });
        }
        return { exitCode: 0 };
      },
      async uploadContent(
        target: SshTarget,
        text: string,
        path: string,
        options: { mode: number },
      ) {
        assert.equal(options.mode, 0o600);
        const config = JSON.parse(text);
        observed.keys.push(config.key);
        await writeFile(
          native(path),
          JSON.stringify({
            ...config,
            payload: native(config.payload),
            ...(wrongKey && target.id === 'producer' && { key: randomBytes(32).toString('hex') }),
          }),
          { mode: options.mode },
        );
      },
    } as unknown as SshService;
    await run({ source, destination, ssh, observed, native });
  } finally {
    await rm(root, { recursive: true, force: true });
  }
}

test('direct archive uses a real authenticated TLS stream and commits only verified bytes', async () => {
  await withPeers(async ({ source, destination, ssh, observed, native }) => {
    const direct = await transferArtifactDirect(
      ssh,
      source,
      destination,
      receipt,
      AbortSignal.timeout(12_000),
    );
    assert.equal(direct, true);
    assert.deepEqual(await readFile(native(destination.path)), payload);
    assert.deepEqual(await readdir(dirname(native(destination.path))), ['restore.tar.gz']);
    assert.deepEqual(await readdir(dirname(native(source.path))), ['artifact.tar.gz']);
    assert.equal(observed.keys.length, 2);
    assert.match(observed.keys[0]!, /^[a-f0-9]{64}$/);
    assert.equal(observed.keys[0], observed.keys[1]);
    assert.ok(observed.stages.every((command) => !command.includes(observed.keys[0]!)));
    assert.ok(observed.stages.every((command) => !command.includes('ssh-credential')));
  });
});

test('direct archive reports relayable failure on a bad capability or altered payload', async () => {
  for (const wrongKey of [false, true]) {
    await withPeers(async ({ source, destination, ssh, native, observed }) => {
      const expected = wrongKey ? receipt : { ...receipt, checksum: '0'.repeat(64) };
      assert.equal(
        await transferArtifactDirect(
          ssh,
          source,
          destination,
          expected,
          AbortSignal.timeout(12_000),
        ),
        false,
      );
      assert.deepEqual(await readdir(dirname(native(destination.path))), []);
      assert.deepEqual(await readdir(dirname(native(source.path))), ['artifact.tar.gz']);
      assert.ok(!observed.stages.some((command) => command.includes('ln -T')));
    }, wrongKey);
  }
});

test('unavailable receiver relays the same staged producer archive and rejects altered relay data', async () => {
  const stagePath = '/home/ops/.veyops/artifacts/.pickup-aaaaaaaa';
  const producer = endpoint('producer', stagePath + '/artifact.tar.gz');
  const consumer = endpoint('consumer', '/home/ops/private/archive.tar.gz');
  const id = '0984325e-ef68-41f8-910f-b381efde89ab';
  const commands: [string, string][] = [];
  const key = randomBytes(32);
  const originalKey = process.env.ENCRYPTION_KEY;
  process.env.ENCRYPTION_KEY = key.toString('hex');
  try {
    const physical = {
      kind: 'FILE' as const,
      location: 'SERVER_PATH' as const,
      owner: 'MANAGED' as const,
      serverId: producer.target.id,
      hostKeyFingerprint: producer.target.hostKeyFingerprint!,
      path: '/home/ops/.veyops/artifacts/' + id + '/payload',
      sha256: receipt.checksum,
      sizeBytes: receipt.sizeBytes,
      ownerToken: createHmac('sha256', key)
        .update(JSON.stringify(['managed-artifact-v1', producer.target.id, id]))
        .digest('hex'),
    };
    let altered = false;
    let uploads = 0;
    let downloads = 0;
    const ssh = {
      async execute(target: SshTarget, command: string, options: SshOptions) {
        commands.push([target.id, command]);
        if (target.id === consumer.target.id && command.includes('command -v node'))
          return { exitCode: 1 }; // Receiver does not have a supported Node runtime.
        if (command.includes('mktemp -d "$root/.pickup-XXXXXXXX"')) {
          assert.equal(target.id, producer.target.id);
          options.onData?.(stagePath + '\n', 'stdout');
        } else if (command.includes('tar -czf')) {
          assert.equal(target.id, producer.target.id);
          options.onData?.(receipt.checksum + ':' + receipt.sizeBytes + '\n', 'stdout');
        }
        return { exitCode: 0 };
      },
      async download(target: SshTarget, from: string, to: string) {
        assert.equal(target.id, producer.target.id);
        assert.equal(from, producer.path);
        downloads++;
        await writeFile(to, altered ? Buffer.alloc(payload.length) : payload);
      },
      async upload(target: SshTarget, from: string, to: string) {
        assert.equal(target.id, consumer.target.id);
        assert.equal(to, consumer.path);
        assert.deepEqual(await readFile(from), payload);
        uploads++;
      },
    } as unknown as SshService;
    const servers = {
      async get(serverId: string) {
        assert.equal(serverId, producer.target.id);
        return producer.target;
      },
    } as unknown as ServersService;
    const service = new ArtifactPhysicalService(ssh, servers, null!, null!, null!);
    const transfer = () =>
      service.stageRemotePathArchive(
        physical,
        consumer.target,
        consumer.path,
        '.',
        AbortSignal.timeout(12_000),
      );
    assert.deepEqual(await transfer(), { ...receipt, mode: 'RELAY' });
    altered = true;
    await assert.rejects(transfer(), /分发产物归档校验失败/);
    assert.equal(downloads, 2);
    assert.equal(uploads, 1);
    assert.equal(
      commands.filter(
        ([host, command]) => host === producer.target.id && command.includes('rmdir --'),
      ).length,
      2,
    );
  } finally {
    if (originalKey === undefined) delete process.env.ENCRYPTION_KEY;
    else process.env.ENCRYPTION_KEY = originalKey;
  }
});
