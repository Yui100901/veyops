import 'reflect-metadata';
import assert from 'node:assert/strict';
import { execFile } from 'node:child_process';
import { randomBytes, randomUUID } from 'node:crypto';
import { createReadStream } from 'node:fs';
import { pipeline } from 'node:stream/promises';
import test from 'node:test';
import { setTimeout as delay } from 'node:timers/promises';
import { promisify } from 'node:util';
import type { SshService, SshTarget } from '../infrastructure/ssh/ssh.service';
import type { CredentialsService } from '../modules/credentials/credentials.service';
import {
  PostgresProtectionEngine,
  ProtectionEngineError,
} from '../modules/service-protection/postgres-protection-engine';

const run = promisify(execFile);

// Only the transport is substituted. Each machine has its own identity, filesystem,
// and network namespace. The real pg_dump, pg_restore and platform probe run inside it.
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
    for (const name of machines) {
      await docker(
        [
          'run',
          '-d',
          '--network',
          'none',
          '--name',
          name,
          '-e',
          'POSTGRES_PASSWORD',
          '--tmpfs',
          '/var/lib/postgresql/data',
          image,
          ...(name === machines[1] ? ['sleep', 'infinity'] : []),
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
    await docker(['exec', storage, 'mkdir', '/vault']);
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
    const target = (id: string) => ({ id }) as SshTarget;
    const engine = new PostgresProtectionEngine(
      {
        execute: async (
          host: SshTarget,
          command: string,
          opts: { variables: { variables: Record<string, string> } },
        ) => ({
          exitCode: 0,
          stdout: (
            await docker(
              ['exec', '-e', 'VEYOPS_PG_REQUEST', host.id, 'sh', '-c', command],
              opts.variables.variables,
            )
          ).stdout,
        }),
        upload: async (host: SshTarget, local: string, remote: string) => {
          // Match SFTP fastPut(mode: 0600) and create the file as the remote user.
          const upload = docker([
            'exec',
            '-i',
            host.id,
            'sh',
            '-c',
            'umask 077; cat > "$1"',
            'sh',
            remote,
          ]);
          await Promise.all([upload, pipeline(createReadStream(local), upload.child.stdin!)]);
        },
        download: async (host: SshTarget, remote: string, local: string) => {
          await docker(['cp', host.id + ':' + remote, local]);
        },
      } as unknown as SshService,
      {
        decrypt: async (id: string) => ({ username: id, password }),
      } as unknown as CredentialsService,
    );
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
    const copy = await engine.backup(randomUUID(), production, vault);
    const check = { schema: 'public', table: 'marker', column: 'value', value: 'release-a' };
    const verified = await engine.verify(copy, vault, isolated, check, production);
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
    await docker(['exec', storage, 'sh', '-c', 'printf broken >> "$1"', 'sh', copy.path]);
    await assert.rejects(
      engine.verify(copy, vault, isolated, check, production),
      (e) => e instanceof ProtectionEngineError && e.code === 'INTEGRITY_FAILED',
    );
    assert.equal(await sql(source, 'select value from public.marker'), 'release-a');
  },
);
