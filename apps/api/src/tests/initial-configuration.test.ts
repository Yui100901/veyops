import 'reflect-metadata';
import { after, test } from 'node:test';
import assert from 'node:assert/strict';
import { createCipheriv, randomBytes, randomUUID } from 'node:crypto';
import { access, mkdir, mkdtemp, readFile, rm, unlink, writeFile } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join, resolve } from 'node:path';
import type { DatabaseService } from '../core/database/database.service';
import type { AiProvidersService } from '../modules/ai/ai-providers.service';
import { sql } from 'kysely';

// This process owns an isolated DATA_DIR before any application module is imported.
// These tests never open the workspace's real encrypted bootstrap envelope.
const isolatedDirectory = mkdtemp(join(tmpdir(), 'veyops-bootstrap-'));
const fakeKey = 'sk-bootstrap-test-key-123456789';
let imports:
  | Promise<{
      Database: (typeof import('../core/database/database.service'))['DatabaseService'];
      Initial: (typeof import('../core/initial-configuration'))['InitialConfigurationService'];
      Auth: (typeof import('../modules/auth/auth.service'))['AuthService'];
      Audit: (typeof import('../modules/audit/audit.service'))['AuditService'];
    }>
  | undefined;
async function classes() {
  if (!imports)
    imports = (async () => {
      process.env.DATA_DIR = await isolatedDirectory;
      const [
        { DatabaseService },
        { InitialConfigurationService },
        { AuthService },
        { AuditService },
      ] = await Promise.all([
        import('../core/database/database.service.js'),
        import('../core/initial-configuration.js'),
        import('../modules/auth/auth.service.js'),
        import('../modules/audit/audit.service.js'),
      ]);
      return {
        Database: DatabaseService,
        Initial: InitialConfigurationService,
        Auth: AuthService,
        Audit: AuditService,
      };
    })();
  return imports;
}
after(async () => {
  const directory = resolve(await isolatedDirectory);
  assert.ok(
    directory.startsWith(resolve(tmpdir()) + '\\') || directory.startsWith(resolve(tmpdir()) + '/'),
  );
  assert.ok(directory.includes('veyops-bootstrap-'));
  await rm(directory, { recursive: true, force: true });
});
function envelope(config: Record<string, unknown>, key: string) {
  const nonce = randomBytes(12);
  const cipher = createCipheriv('aes-256-gcm', Buffer.from(key, 'hex'), nonce);
  const ciphertext = Buffer.concat([cipher.update(JSON.stringify(config), 'utf8'), cipher.final()]);
  return {
    version: 1,
    nonce: nonce.toString('base64'),
    authTag: cipher.getAuthTag().toString('base64'),
    ciphertext: ciphertext.toString('base64'),
  };
}
async function fixture(withAdmin = true) {
  const { Database, Initial, Auth, Audit } = await classes();
  const directory = await isolatedDirectory;
  const file = join(directory, 'config', 'ai-bootstrap.json');
  await mkdir(join(directory, 'config'), { recursive: true });
  await unlink(file).catch((e: NodeJS.ErrnoException) => {
    if (e.code !== 'ENOENT') throw e;
  });
  process.env.DATABASE_CLIENT = 'sqlite';
  process.env.DATABASE_PATH = join(directory, `${randomUUID()}.db`);
  process.env.ENCRYPTION_KEY = randomBytes(32).toString('hex');
  const database: DatabaseService = new Database();
  await database.onModuleInit();
  const adminId = randomUUID();
  const viewerId = randomUUID();
  if (withAdmin)
    await database.db
      .insertInto('users')
      .values({
        id: adminId,
        username: 'bootstrap-admin',
        role: 'ADMIN',
        status: 'ACTIVE',
        password_hash: 'unused',
        created_at: Date.now(),
        updated_at: Date.now(),
      })
      .execute();
  await database.db
    .insertInto('users')
    .values({
      id: viewerId,
      username: 'bootstrap-viewer',
      role: 'VIEWER',
      status: 'ACTIVE',
      password_hash: 'unused',
      created_at: Date.now(),
      updated_at: Date.now(),
    })
    .execute();
  const [
    { AiProvidersService },
    { CredentialsService },
    { AiRepository },
    { OpenAiCompatibleService },
  ] = await Promise.all([
    import('../modules/ai/ai-providers.service.js'),
    import('../modules/credentials/credentials.service.js'),
    import('../modules/ai/ai.repository.js'),
    import('../infrastructure/ai-provider/openai-compatible.service.js'),
  ]);
  const audit = new Audit(database);
  const credentials = new CredentialsService(database, audit);
  const providers = new AiProvidersService(
    new AiRepository(database),
    credentials,
    new OpenAiCompatibleService(),
    audit,
  );
  const initial = new Initial(database, providers);
  const diagnostics: string[] = [];
  const logger = (
    initial as unknown as {
      logger: { log: (message: string) => void; warn: (message: string) => void };
    }
  ).logger;
  logger.log = (message) => diagnostics.push(message);
  logger.warn = (message) => diagnostics.push(message);
  const config = {
    name: 'Fixture Provider',
    baseUrl: 'https://example.com/v1/',
    model: 'test-model',
    apiKey: fakeKey,
    enabled: true,
    timeoutSeconds: 20,
  };
  return {
    initial,
    database,
    file,
    adminId,
    viewerId,
    config,
    credentials,
    providers,
    diagnostics,
    async providerCount() {
      return (await providers.list()).length;
    },
    async write(value: unknown = envelope(config, process.env.ENCRYPTION_KEY!)) {
      await writeFile(file, JSON.stringify(value), { mode: 0o600 });
    },
    auth() {
      return new Auth(database, new Audit(database), initial);
    },
    async close() {
      await database.onApplicationShutdown();
    },
  };
}

test('encrypted bootstrap decrypts a fake AES-GCM envelope once and removes the pending file', async () => {
  const f = await fixture();
  try {
    await f.write();
    assert.equal((await readFile(f.file, 'utf8')).includes(fakeKey), false);
    const { Initial } = await classes();
    const second = new Initial(f.database, f.providers);
    await Promise.all([
      f.initial.apply(f.adminId),
      f.initial.apply(f.adminId),
      second.apply(f.adminId),
    ]);
    assert.equal(await f.providerCount(), 1);
    assert.equal((await f.credentials.list()).length, 1);
    const [provider] = await f.providers.list();
    assert.equal(provider!.baseUrl, 'https://example.com/v1');
    assert.equal((await f.credentials.decrypt(provider!.credentialId!)).apiKey, fakeKey);
    await assert.rejects(access(f.file));
    await f.initial.apply(f.adminId);
    assert.equal(await f.providerCount(), 1);
    assert.equal(
      f.diagnostics.some((m) => m.includes(fakeKey)),
      false,
    );
  } finally {
    await f.close();
  }
});
test('bootstrap idempotence matches normalized URLs and preserves a deliberately disabled existing provider', async () => {
  const f = await fixture();
  try {
    await f.write(envelope({ ...f.config, enabled: false }, process.env.ENCRYPTION_KEY!));
    await f.initial.apply(f.adminId);
    assert.equal((await f.providers.list())[0]!.enabled, false);
    await f.write();
    await f.initial.apply(f.adminId);
    assert.equal(await f.providerCount(), 1);
    assert.equal((await f.providers.list())[0]!.enabled, false);
    await assert.rejects(access(f.file));
  } finally {
    await f.close();
  }
});
test('startup waits for an active administrator and never imports as VIEWER or disabled ADMIN', async () => {
  const f = await fixture(false);
  try {
    await f.write();
    await f.initial.onApplicationBootstrap();
    assert.equal(await f.providerCount(), 0);
    await access(f.file);
    await f.initial.apply(f.viewerId);
    assert.equal(await f.providerCount(), 0);
    await access(f.file);
    await f.database.db
      .insertInto('users')
      .values({
        id: f.adminId,
        username: 'disabled-admin',
        role: 'ADMIN',
        status: 'DISABLED',
        password_hash: 'unused',
        created_at: Date.now(),
        updated_at: Date.now(),
      })
      .execute();
    await f.initial.onApplicationBootstrap();
    assert.equal(await f.providerCount(), 0);
    await f.database.db
      .updateTable('users')
      .set({ status: 'ACTIVE' })
      .where('id', '=', f.adminId)
      .execute();
    await f.initial.onApplicationBootstrap();
    assert.equal(await f.providerCount(), 1);
  } finally {
    await f.close();
  }
});
test('tampered authentication tags, wrong master keys, malformed envelopes and missing API keys retain encrypted input without throwing', async () => {
  const f = await fixture();
  try {
    const tampered = envelope(f.config, process.env.ENCRYPTION_KEY!);
    tampered.authTag = randomBytes(16).toString('base64');
    await f.write(tampered);
    await f.initial.apply(f.adminId);
    await access(f.file);
    assert.equal(await f.providerCount(), 0);
    await f.write(envelope(f.config, randomBytes(32).toString('hex')));
    await f.initial.apply(f.adminId);
    assert.equal(await f.providerCount(), 0);
    await f.write({ version: 2, nonce: '', authTag: '', ciphertext: '' });
    await f.initial.apply(f.adminId);
    assert.equal(await f.providerCount(), 0);
    const withoutKey: Record<string, unknown> = { ...f.config };
    delete withoutKey.apiKey;
    await f.write(envelope(withoutKey, process.env.ENCRYPTION_KEY!));
    await f.initial.apply(f.adminId);
    await access(f.file);
    assert.equal(await f.providerCount(), 0);
    assert.equal(
      f.diagnostics.some((m) => m.includes(fakeKey)),
      false,
    );
  } finally {
    await f.close();
  }
});
test('failed optional provider creation does not block initial administrator login', async () => {
  const f = await fixture(false);
  try {
    // Remove the synthetic VIEWER so startup can initialize a fresh database.
    await f.database.db.deleteFrom('users').where('id', '=', f.viewerId).execute();
    await f.write();
    // Fail after credential insertion so this also exercises the provider transaction rollback.
    await sql
      .raw(
        `create trigger fail_provider before insert on ai_providers
      begin select raise(abort, '${fakeKey}'); end`,
      )
      .execute(f.database.db);
    process.env.ADMIN_PASSWORD = 'bootstrap-login-test-1234';
    const auth = f.auth();
    await auth.onApplicationBootstrap();
    const session = await auth.login('root', 'bootstrap-login-test-1234');
    assert.equal(session.user.role, 'ADMIN');
    assert.equal(session.user.mustChangePassword, false);
    assert.equal(session.user.passwordChangeRecommended, true);
    assert.equal(session.token.length, 64);
    assert.equal(await f.providerCount(), 0);
    assert.deepEqual(await f.credentials.list(), []);
    await access(f.file);
    assert.equal(
      f.diagnostics.some((m) => m.includes(fakeKey)),
      false,
    );
    process.env.ADMIN_PASSWORD = 'different-bootstrap-password';
    await auth.onApplicationBootstrap();
    await assert.rejects(auth.login('root', 'different-bootstrap-password'), /用户名或密码错误/);
  } finally {
    delete process.env.ADMIN_PASSWORD;
    await f.close();
  }
});

test('concurrent fresh startups print one generated password after persistence and preserve it on restart', async (context) => {
  const f = await fixture(false);
  const { Database, Initial, Auth, Audit } = await classes();
  const secondDatabase = new Database();
  const secondInitial = new Initial(secondDatabase, {} as AiProvidersService);
  const second = new Auth(secondDatabase, new Audit(secondDatabase), secondInitial);
  const original = f.auth();
  const output = context.mock.method(console, 'log', () => {});
  try {
    delete process.env.ADMIN_PASSWORD;
    await f.database.db.deleteFrom('users').where('id', '=', f.viewerId).execute();
    await Promise.all([original.onApplicationBootstrap(), second.onApplicationBootstrap()]);
    assert.equal(output.mock.callCount(), 1);
    const generated = String(output.mock.calls[0]?.arguments[0] || '').match(
      /root: ([A-Za-z0-9_-]{32})$/,
    )?.[1];
    assert.ok(generated, 'startup must print a usable randomly generated password');
    const users = await f.database.db
      .selectFrom('users')
      .select(['username', 'role', 'must_change_password', 'password_change_recommended'])
      .execute();
    assert.deepEqual(users, [
      { username: 'root', role: 'ADMIN', must_change_password: 0, password_change_recommended: 1 },
    ]);
    const session = await original.login('root', generated);
    assert.equal(session.user.mustChangePassword, false);
    assert.equal(session.user.passwordChangeRecommended, true);
    await original.dismissPasswordReminder(session.user.id);
    assert.equal((await original.resolve(session.token)).passwordChangeRecommended, false);
    process.env.ADMIN_PASSWORD = 'fixture-restart-ignored';
    await second.onApplicationBootstrap();
    assert.equal(output.mock.callCount(), 1);
    await assert.rejects(second.login('root', 'fixture-restart-ignored'), /用户名或密码错误/);
    const repeated = (await second.login('root', generated)).user;
    assert.equal(repeated.id, session.user.id);
    assert.equal(repeated.passwordChangeRecommended, false);
  } finally {
    delete process.env.ADMIN_PASSWORD;
    await secondDatabase.onApplicationShutdown();
    await f.close();
  }
});

test('password rotation fences sessions created concurrently with the initial password', async () => {
  const f = await fixture(false);
  try {
    await f.database.db.deleteFrom('users').where('id', '=', f.viewerId).execute();
    const oldPassword = 'fixture-race-initial-password';
    const newPassword = 'fixture-race-changed-password';
    process.env.ADMIN_PASSWORD = oldPassword;
    const auth = f.auth();
    await auth.onApplicationBootstrap();
    const { token, user } = await auth.login('root', oldPassword);
    const change = auth.changePassword(user.id, token, oldPassword, newPassword);
    const logins = Promise.allSettled(
      Array.from({ length: 8 }, () => auth.login('root', oldPassword)),
    );
    await change;
    for (const result of await logins) {
      if (result.status === 'fulfilled') {
        assert.equal(result.value.user.passwordChangeRecommended, true);
        await assert.rejects(auth.resolve(result.value.token), /登录已过期/);
      } else assert.match(String(result.reason), /用户名或密码错误/);
    }
    await assert.rejects(auth.resolve(token), /登录已过期/);
    const next = await auth.login('root', newPassword);
    assert.equal((await auth.resolve(next.token)).mustChangePassword, false);
    assert.equal(next.user.passwordChangeRecommended, false);
  } finally {
    delete process.env.ADMIN_PASSWORD;
    await f.close();
  }
});
