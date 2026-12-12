import 'reflect-metadata';
import assert from 'node:assert/strict';
import { execFile } from 'node:child_process';
import { randomBytes, randomUUID } from 'node:crypto';
import { mkdtemp, readFile, rm } from 'node:fs/promises';
import { join } from 'node:path';
import { tmpdir } from 'node:os';
import test from 'node:test';
import { setTimeout as delay } from 'node:timers/promises';
import { promisify } from 'node:util';
import { SshService, type SshTarget } from '../infrastructure/ssh/ssh.service';
import type { CredentialsService } from '../modules/credentials/credentials.service';
import {
  PostgresProtectionEngine,
  ProtectionEngineError,
} from '../modules/service-protection/postgres-protection-engine';

const run = promisify(execFile);

// Production SSH and SFTP connect to three separate OpenSSH servers with pinned host keys.
test(
  'restore an off-host dump into a separate PostgreSQL cluster and retain the source',
  { skip: !process.env.VEYOPS_TEST_PG_MACHINE_IMAGE, timeout: 150000 },
  async (t) => {
    const image = process.env.VEYOPS_TEST_PG_MACHINE_IMAGE!;
    const prefix = 'veyops-pg-' + randomUUID().slice(0, 8),
      password = randomBytes(16).toString('hex');
    const machines = ['source', 'vault', 'validation'].map((k) => prefix + '-' + k);
    const docker = (args: string[], env: NodeJS.ProcessEnv = {}) =>
      run('docker', args, { env: { ...process.env, ...env }, timeout: 45000, maxBuffer: 1 << 20 });
    const sql = async (host: string, query: string) =>
      (
        await docker(
          [
            'exec',
            '-e',
            'PGPASSWORD',
            host,
            'psql',
            '-h',
            '127.0.0.1',
            '-U',
            'postgres',
            '-qAt',
            '-v',
            'ON_ERROR_STOP=1',
            '-c',
            query,
          ],
          { PGPASSWORD: password },
        )
      ).stdout.trim();
    const directory = await mkdtemp(join(tmpdir(), 'veyops-pg-ssh-'));
    t.after(() => rm(directory, { recursive: true, force: true }));
    const key = join(directory, 'identity');
    await run('ssh-keygen', ['-q', '-t', 'ed25519', '-N', '', '-f', key]);
    const targets = new Map<string, SshTarget>();
    for (const name of machines) {
      await docker(
        [
          'run',
          '-d',
          '-p',
          '127.0.0.1::22',
          '--name',
          name,
          '-e',
          'POSTGRES_PASSWORD',
          '--tmpfs',
          '/var/lib/postgresql/data',
          ...(name === machines[1] ? ['--tmpfs', '/vault:size=8m'] : []),
          image,
          ...(name === machines[1]
            ? ['sleep', 'infinity']
            : ['postgres', '-c', 'listen_addresses=127.0.0.1']),
        ],
        { POSTGRES_PASSWORD: password },
      );
      t.after(() => docker(['rm', '-f', '-v', name]).then(() => undefined));
      await docker([
        'exec',
        name,
        'sh',
        '-c',
        'printf "%s\\n" "$1" > /etc/machine-id',
        'sh',
        randomBytes(16).toString('hex'),
      ]);
      await docker([
        'exec',
        name,
        'sh',
        '-ec',
        [
          'mkdir -p /run/sshd',
          "useradd -m -s /bin/sh -p '*' drillssh",
          'install -d -m 0700 -o drillssh /home/drillssh/.ssh',
          'ssh-keygen -q -t ed25519 -N "" -f /tmp/drill-host-key',
        ].join(' && '),
      ]);
      await docker(['cp', key + '.pub', name + ':/home/drillssh/.ssh/authorized_keys']);
      await docker([
        'exec',
        name,
        'sh',
        '-ec',
        'chown drillssh /home/drillssh/.ssh/authorized_keys && chmod 600 /home/drillssh/.ssh/authorized_keys && /usr/sbin/sshd -h /tmp/drill-host-key -o PasswordAuthentication=no -o KbdInteractiveAuthentication=no -o PermitRootLogin=no',
      ]);
      const fingerprint = (
        await docker(['exec', name, 'ssh-keygen', '-lf', '/tmp/drill-host-key.pub'])
      ).stdout.split(/\s+/)[1]!;
      const port = Number((await docker(['port', name, '22/tcp'])).stdout.trim().split(':').pop());
      targets.set(name, {
        id: name,
        name,
        host: '127.0.0.1',
        port,
        username: 'drillssh',
        credentialId: 'drill-ssh',
        credentialNonce: 'ssh-revision',
        hostKeyFingerprint: fingerprint,
      });
    }
    const [source, storage, validation] = machines;
    await Promise.all(
      [source, validation].map(async (host) => {
        for (let i = 0; i < 80; i++) {
          try {
            if ((await sql(host, 'select 1')) === '1') return;
          } catch {
            /* cluster is starting */
          }
          await delay(500);
        }
        throw new Error('PostgreSQL fixture did not become ready');
      }),
    );
    await docker(['exec', storage, 'chown', 'drillssh', '/vault']);
    await sql(
      source,
      "create table public.marker(value text); insert into public.marker values ('release-a')",
    );
    await sql(
      validation,
      "create role drill login createdb password '" +
        password +
        "'; grant execute on function pg_catalog.pg_control_system() to drill",
    );
    const target = (id: string) => targets.get(id)!;
    const privateKey = await readFile(key, 'utf8');
    const credentials = {
      decrypt: async (id: string, nonce?: string) => {
        if (id === 'drill-ssh') {
          assert.equal(nonce, 'ssh-revision');
          return { privateKey };
        }
        assert.equal(nonce, 'test');
        return { username: id, password };
      },
    } as unknown as CredentialsService;
    const ssh = new SshService(credentials);
    const engine = new PostgresProtectionEngine(ssh, credentials);
    const endpoint = (id: string, user: string) => ({
      target: target(id),
      database: 'postgres',
      port: 5432,
      credentialId: user,
      credentialNonce: 'test',
    });
    const production = endpoint(source, 'postgres'),
      isolated = endpoint(validation, 'drill');
    const vault = { target: target(storage), directory: '/vault' };
    const stages: string[] = [];
    const enter = async (stage: string) => {
      stages.push(stage);
    };
    const copy = await engine.backup(randomUUID(), production, vault, undefined, enter);
    assert.deepEqual(stages, ['DUMP', 'TRANSFER_TO_VAULT', 'PUBLISH']);
    stages.length = 0;
    assert.equal(copy.dumpMajor, Math.floor(Number(await sql(source, 'show server_version_num')) / 10000));
    const check = { schema: 'public', table: 'marker', column: 'value', value: 'release-a' };
    const verified = await engine.verify(
      copy,
      vault,
      isolated,
      check,
      production,
      undefined,
      enter,
    );
    assert.deepEqual(stages, ['INSPECT_COPY', 'TRANSFER_TO_DRILL', 'RESTORE_AND_CHECK']);
    assert.equal(verified.restoreMajor, copy.dumpMajor);
    await assert.rejects(
      engine.verify(
        { ...copy, dumpMajor: copy.dumpMajor! + 1 },
        vault,
        isolated,
        check,
        production,
      ),
      (e) => e instanceof ProtectionEngineError && e.code === 'TOOL_VERSION_MISMATCH',
    );
    assert.match(verified.database, /^veyops_verify_[a-f0-9]{32}$/);
    assert.equal(
      await sql(
        validation,
        "select count(*) from pg_database where datname like 'veyops_verify_%'",
      ),
      '0',
    );
    await assert.rejects(
      engine.verify(copy, vault, production, check, production),
      (e) => e instanceof ProtectionEngineError && e.code === 'ISOLATION_FAILED',
    );
    // Leave room for staging metadata and force ENOSPC while SFTP writes the larger dump.
    await sql(
      source,
      'create table public.filler as select md5(i::text) from generate_series(1,50000) i',
    );
    await docker([
      'exec',
      storage,
      'sh',
      '-ec',
      'blocks=$(df --output=avail -B4096 /vault | tail -1); dd if=/dev/zero of=/vault/occupied bs=4096 count=$((blocks - 16)) status=none',
    ]);
    const vaultFiles = () =>
      docker([
        'exec',
        storage,
        'find',
        '/vault/.veyops-postgres',
        '-mindepth',
        '1',
        '-printf',
        '%P\n',
      ]).then((r) => r.stdout.trim().split('\n').sort());
    const retained = await vaultFiles();
    const failedId = randomUUID();
    await assert.rejects(
      engine.backup(failedId, production, vault),
      (e) => e instanceof ProtectionEngineError && e.code === 'STORAGE_FAILED',
    );
    await docker(['exec', storage, 'rm', '/vault/occupied']);
    assert.deepEqual(await vaultFiles(), retained);
    await engine.verify(copy, vault, isolated, check, production);
    await docker(['exec', storage, 'sh', '-c', 'printf broken >> "$1"', 'sh', copy.path]);
    await assert.rejects(
      engine.verify(copy, vault, isolated, check, production),
      (e) => e instanceof ProtectionEngineError && e.code === 'INTEGRITY_FAILED',
    );
    assert.equal(await sql(source, 'select value from public.marker'), 'release-a');
  },
);
