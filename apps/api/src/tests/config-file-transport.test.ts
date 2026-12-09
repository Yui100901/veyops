import { strict as assert } from 'node:assert';
import { execFile } from 'node:child_process';
import { createHash, randomUUID } from 'node:crypto';
import {
  chmod,
  link,
  lstat,
  mkdir,
  mkdtemp,
  readFile,
  rename,
  rm,
  stat,
  symlink,
  writeFile,
} from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import test from 'node:test';
import {
  type SshOptions,
  type SshService,
  type SshTarget,
} from '../infrastructure/ssh/ssh.service';
import {
  ConfigFileTransport,
  type ConfigFileApply,
  maxConfigFileBytes,
  validConfigFilePath,
} from '../modules/servers/config-file-transport';

const digest = (value: string) => createHash('sha256').update(value).digest('hex');
const target = { id: 'test' } as SshTarget;
const linux = { skip: process.platform !== 'linux' };

function localTransport() {
  let calls = 0;
  return {
    count: () => calls,
    transport: new ConfigFileTransport({
      async execute(_target: SshTarget, command: string, options: SshOptions) {
        calls++;
        // Exercise the exact SSH command and stdin protocol against the local Linux file system.
        assert(!command.includes('credential contents'));
        assert(!command.includes('veyops-config-fixture-'));
        assert(!options.onData);
        return new Promise((resolve, reject) => {
          const child = execFile(
            'sh',
            ['-c', command],
            { timeout: 10000, maxBuffer: 3 * 1024 * 1024 },
            (err, stdout, stderr) => {
              if (err) return reject(err);
              assert.equal(stderr, '');
              resolve({ exitCode: 0, stdout });
            },
          );
          child.stdin!.end(options.stdin);
        });
      },
    } as SshService),
  };
}

test(
  'reads bounded UTF-8 text or a digest without following filesystem aliases',
  linux,
  async () => {
    const dir = await mkdtemp(join(tmpdir(), 'veyops-config-fixture-'));
    try {
      const { transport, count } = localTransport();
      const path = join(dir, 'application.conf');
      await writeFile(path, 'credential contents 多字节\r\n');
      const digestOnly = await transport.read(target, path, false);
      assert.deepEqual(Object.keys(digestOnly).sort(), ['digest', 'state', 'token']);
      assert.equal(digestOnly.digest, digest('credential contents 多字节\r\n'));
      assert.equal(
        (await transport.read(target, path, true)).content,
        'credential contents 多字节\r\n',
      );
      assert.equal((await transport.read(target, join(dir, 'absent'), true)).state, 'MISSING');
      assert.equal(
        (await transport.read(target, join(dir, 'no-parent', 'app'), false)).state,
        'MISSING_PARENT',
      );
      await symlink(path, join(dir, 'alias'));
      await symlink(dir, join(dir, 'dir-alias'));
      assert.equal((await transport.read(target, join(dir, 'alias'), true)).state, 'UNSAFE');
      assert.equal(
        (await transport.read(target, join(dir, 'dir-alias', 'application.conf'), true)).state,
        'UNSAFE',
      );
      await writeFile(path, Buffer.alloc(maxConfigFileBytes + 1, 65));
      assert.equal((await transport.read(target, path, true)).state, 'TOO_LARGE');
      await writeFile(path, Buffer.from([0xff, 0xfe]));
      assert.equal((await transport.read(target, path, true)).state, 'UNSUPPORTED');
      const networkCalls = count();
      for (const unsafe of [
        '../app.conf',
        '/dev/zero',
        '/proc/self/environ',
        '/tmp/../etc/app.conf',
        '/tmp//a',
        '/tmp/.veyops-config-state/x',
        '/opt/a\nb',
      ]) {
        assert.equal(validConfigFilePath(unsafe), false);
        assert.equal((await transport.read(target, unsafe, true)).state, 'UNSAFE');
      }
      assert.equal(count(), networkCalls);
    } finally {
      await rm(dir, { recursive: true, force: true });
    }
  },
);

test(
  'applies validated files atomically, preserves the original and restores only its own write',
  linux,
  async () => {
    const dir = await mkdtemp(join(tmpdir(), 'veyops-config-fixture-'));
    try {
      const { transport } = localTransport();
      const path = join(dir, 'app.json'),
        original = '{"key":"credential contents"}\n';
      await writeFile(path, original);
      await chmod(path, 0o640);
      const before = await stat(path);
      const expected = await transport.read(target, path, false);
      const op: ConfigFileApply = {
        path,
        expected,
        content: 'broken JSON',
        create: false,
        validation: 'JSON',
        operationId: randomUUID(),
      };
      assert.equal((await transport.apply(target, op)).status, 'VALIDATION_FAILED');
      assert.equal(await readFile(path, 'utf8'), original);
      assert.equal((await stat(path)).mode, before.mode);
      op.content = '{"key":"new"}\n';
      const result = await transport.apply(target, op);
      assert.deepEqual(result, { status: 'APPLIED', digest: digest(op.content) });
      assert.equal(await readFile(path, 'utf8'), op.content);
      const current = await stat(path),
        backup = await stat(join(dir, '.veyops-config-state', op.operationId, 'stage'));
      assert.equal(current.mode, before.mode);
      assert.equal(current.uid, before.uid);
      assert.equal(current.gid, before.gid);
      assert.equal(backup.ino, before.ino);
      assert.equal(
        (await stat(join(dir, '.veyops-config-state', op.operationId))).mode & 0o777,
        0o700,
      );
      assert.equal((await transport.apply(target, op)).status, 'APPLIED');
      assert.equal((await stat(path)).ino, current.ino);
      assert.equal((await transport.apply(target, { ...op, content: '{}' })).status, 'CONFLICT');
      const restored = await transport.restore(target, op);
      assert.deepEqual(restored, { status: 'RESTORED', digest: digest(original) });
      assert.equal((await stat(path)).ino, before.ino);
      assert.equal(await readFile(path, 'utf8'), original);
      assert.equal((await transport.restore(target, op)).status, 'RESTORED');
      assert.equal((await transport.apply(target, op)).status, 'CONFLICT');
      const fresh = {
        ...op,
        expected: await transport.read(target, path, false),
        operationId: randomUUID(),
      };
      assert.equal((await transport.apply(target, fresh)).status, 'APPLIED');
      await writeFile(path, 'manual edit after publication');
      assert.equal((await transport.restore(target, fresh)).status, 'CONFLICT');
      assert.equal(await readFile(path, 'utf8'), 'manual edit after publication');
    } finally {
      await rm(dir, { recursive: true, force: true });
    }
  },
);

test(
  'fails closed on changed bytes, inodes, file types, parent directories and unconfirmed creation',
  linux,
  async () => {
    const dir = await mkdtemp(join(tmpdir(), 'veyops-config-fixture-'));
    try {
      const { transport } = localTransport();
      const sub = join(dir, 'host'),
        other = join(dir, 'renamed');
      await mkdir(sub);
      const path = join(sub, 'config.ini');
      const fresh = async (): Promise<ConfigFileApply> => ({
        path,
        expected: await transport.read(target, path, false),
        content: '[new]\nx=1\n',
        create: false,
        validation: 'INI',
        operationId: randomUUID(),
      });
      await writeFile(path, '[old]\nx=0\n');
      const beforeEdit = await fresh();
      await writeFile(path, '[manual]\nx=3\n');
      assert.equal((await transport.apply(target, beforeEdit)).status, 'CONFLICT');
      const replaced = await fresh();
      await writeFile(join(sub, 'replacement'), '[manual]\nx=3\n');
      await rename(join(sub, 'replacement'), path);
      assert.equal((await transport.apply(target, replaced)).status, 'CONFLICT');
      const aliasChanged = await fresh();
      await rename(path, join(sub, 'elsewhere'));
      await symlink(join(sub, 'elsewhere'), path);
      assert.equal((await transport.apply(target, aliasChanged)).status, 'CONFLICT');
      assert.equal(await readFile(join(sub, 'elsewhere'), 'utf8'), '[manual]\nx=3\n');
      await rm(path);
      const absent = await fresh();
      assert.equal((await transport.apply(target, absent)).status, 'CONFLICT');
      await rename(sub, other);
      await mkdir(sub);
      assert.equal((await transport.apply(target, { ...absent, create: true })).status, 'CONFLICT');
      const create = { ...(await fresh()), create: true };
      assert.equal(
        (await transport.apply(target, { ...create, content: 'not an ini file' })).status,
        'VALIDATION_FAILED',
      );
      assert.equal((await transport.apply(target, create)).status, 'APPLIED');
      assert.equal((await lstat(path)).mode & 0o777, 0o600);
      assert.equal((await transport.apply(target, create)).status, 'APPLIED');
      assert.equal((await transport.restore(target, create)).status, 'RESTORED');
      assert.equal((await transport.read(target, path, false)).state, 'MISSING');
      assert.equal((await transport.restore(target, create)).status, 'RESTORED');
      // Creating a hard link outside the selected path must not silently detach another config.
      await writeFile(path, '[one]\nx=1');
      await link(path, join(sub, 'hard'));
      assert.equal((await transport.apply(target, await fresh())).status, 'CONFLICT');
      assert.equal(await readFile(join(sub, 'hard'), 'utf8'), '[one]\nx=1');
    } finally {
      await rm(dir, { recursive: true, force: true });
    }
  },
);

test(
  'recovers a committed rename with an unfinished receipt and serializes simultaneous writes',
  linux,
  async () => {
    const dir = await mkdtemp(join(tmpdir(), 'veyops-config-fixture-'));
    try {
      const { transport } = localTransport(),
        path = join(dir, 'app.conf');
      await writeFile(path, 'previous');
      const expected = await transport.read(target, path, false);
      const req: ConfigFileApply = {
        path,
        expected,
        content: 'ours',
        create: false,
        validation: 'NONE',
        operationId: randomUUID(),
      };
      const competing = { ...req, operationId: randomUUID(), content: 'theirs' };
      const outcomes = await Promise.all([req, competing].map((op) => transport.apply(target, op)));
      assert.deepEqual(outcomes.map((r) => r.status).sort(), ['APPLIED', 'CONFLICT']);
      const winner = outcomes[0].status === 'APPLIED' ? req : competing;
      const receipt = join(dir, '.veyops-config-state', winner.operationId, 'receipt');
      const saved = await readFile(receipt, 'utf8');
      // Preserve Linux's 64-bit nanosecond timestamps while simulating a lost receipt.
      await writeFile(receipt, saved.replace('"phase": "APPLIED"', '"phase": "PREPARED"'));
      assert.equal((await transport.apply(target, winner)).status, 'APPLIED');
      await writeFile(receipt, saved.replace('"phase": "APPLIED"', '"phase": "PREPARED"'));
      assert.equal((await transport.restore(target, winner)).status, 'RESTORED');
      assert.equal(await readFile(path, 'utf8'), 'previous');
      // With the original back at the target and staged bytes still private,
      // a PREPARED receipt cannot authorize publishing anything during restore.
      await writeFile(receipt, saved.replace('"phase": "APPLIED"', '"phase": "PREPARED"'));
      assert.equal((await transport.restore(target, winner)).status, 'CONFLICT');
      assert.equal(await readFile(path, 'utf8'), 'previous');
    } finally {
      await rm(dir, { recursive: true, force: true });
    }
  },
);
