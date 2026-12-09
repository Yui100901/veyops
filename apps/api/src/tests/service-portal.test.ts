import 'reflect-metadata';
import assert from 'node:assert/strict';
import { randomBytes, randomUUID } from 'node:crypto';
import { test } from 'node:test';
import { Test } from '@nestjs/testing';
import type { NestExpressApplication } from '@nestjs/platform-express';
import request from 'supertest';
import { graphUnscopedArtifactServiceSlug } from '../modules/pipelines/delivery-execution-profile';
import type { AddressProbeSummary } from '../modules/address-probes/address-probe.types';
import { postgresTestUrl, withIsolatedPostgres } from './helpers/isolated-postgres';

type Entry = {
  id: string;
  name: string;
  projectId: string;
  projectName: string;
  tags: string[];
  favorite: boolean;
  addresses: { id: string; name: string; url: string; probe?: AddressProbeSummary }[];
};
async function checkPortal(databaseUrl?: string) {
  const password = randomBytes(20).toString('hex');
  Object.assign(process.env, {
    DATABASE_CLIENT: databaseUrl ? 'postgres' : 'sqlite',
    DATABASE_PATH: ':memory:',
    WORKER_ENABLED: 'false',
    ADMIN_PASSWORD: password,
    COOKIE_SECURE: 'false',
    ENCRYPTION_KEY: randomBytes(32).toString('hex'),
  });
  if (databaseUrl) process.env.DATABASE_URL = databaseUrl;
  const { AppModule } = await import('../app.module.js');
  const { DatabaseService } = await import('../core/database/database.service.js');
  const { configureApp } = await import('../bootstrap.js');
  const mod = await Test.createTestingModule({ imports: [AppModule] }).compile();
  const app = mod.createNestApplication<NestExpressApplication>({ logger: false });
  configureApp(app);
  try {
    await app.init();
    const { db } = app.get(DatabaseService);
    const server = app.getHttpServer(),
      admin = request.agent(server),
      viewer = request.agent(server);
    const path = '/api/v1/service-portal';
    const root = await db
      .selectFrom('users')
      .select(['id', 'password_hash'])
      .where('username', '=', 'root')
      .executeTakeFirstOrThrow();
    const time = { created_at: 1, updated_at: 1 };
    const viewerId = randomUUID();
    await db
      .insertInto('users')
      .values({
        id: viewerId,
        username: 'reader',
        password_hash: root.password_hash,
        role: 'VIEWER',
        ...time,
      })
      .execute();
    await admin.post('/api/v1/auth/login').send({ username: 'root', password }).expect(201);
    await viewer.post('/api/v1/auth/login').send({ username: 'reader', password }).expect(201);
    await request(server).get(path).expect(401);
    await request(server)
      .get(path + '/options')
      .query({ kind: 'projects' })
      .expect(401);

    const projects = Array.from({ length: 32 }, (_, i) => ({
      id: randomUUID(),
      name: 'Project ' + String(i).padStart(2, '0'),
      slug: 'p' + i,
      tags_json: JSON.stringify(['area', 'tag-' + String(i).padStart(2, '0')]),
      created_by: root.id,
      ...time,
    }));
    const services = projects.map((p, i) => ({
      id: randomUUID(),
      project_id: p.id,
      name: i < 2 ? '后台' : 'web-' + i,
      slug: 'web',
      ...time,
    }));
    await db.insertInto('projects').values(projects).execute();
    await db.insertInto('services').values(services).execute();
    const [a, b] = services;
    const hidden = randomUUID(),
      hostId = randomUUID(),
      mainId = randomUUID(),
      docsId = randomUUID();
    await db
      .insertInto('services')
      .values({
        ...a,
        id: hidden,
        slug: graphUnscopedArtifactServiceSlug,
        name: 'artifact placeholder',
      })
      .execute();
    await db
      .insertInto('servers')
      .values({ id: hostId, name: 'gateway', host: 'intranet.test', username: 'ops', ...time })
      .execute();
    await db
      .insertInto('service_addresses')
      .values([
        { id: docsId, service_id: a.id, position: 1, name: 'API docs', url: 'https://docs.test/' },
        {
          id: mainId,
          service_id: a.id,
          position: 0,
          name: 'Main_100%',
          url: 'https://fallback.test/',
          binding_server_id: hostId,
          binding_json: JSON.stringify({ protocol: 'https', port: 8443, path: '/app' }),
        },
      ])
      .execute();

    const read = async (
      query: Record<string, string | number> = {},
      who = viewer,
    ): Promise<{ items: Entry[]; total: number; page: number }> =>
      (await who.get(path).query(query).expect(200)).body.data;
    const options = async (kind: string, query: Record<string, string | number> = {}) =>
      (
        await viewer
          .get(path + '/options')
          .query({ kind, ...query })
          .expect(200)
      ).body.data;
    const [projectsPage, tagsPage] = await Promise.all([
      options('projects', { page: 2 }),
      options('tags', { page: 2 }),
    ]);
    assert.deepEqual(
      [projectsPage.page, projectsPage.total, projectsPage.items.length],
      [2, 32, 2],
    );
    assert.deepEqual([tagsPage.total, tagsPage.items.length], [33, 3]);
    assert.deepEqual((await options('tags', { q: 'tag-31' })).items, [
      { id: 'tag-31', name: 'tag-31' },
    ]);
    assert.equal((await read({ page: 100, pageSize: 10 })).page, 4);
    assert.equal((await read({ page: 100, pageSize: 10 })).items.length, 2);
    await viewer.get(path).query({ pageSize: 51 }).expect(400);
    await viewer.get(path).query({ favorites: 'invalid' }).expect(400);
    const sharedName = await read({ q: '后台' });
    assert.equal(sharedName.total, 2);
    assert.deepEqual(
      sharedName.items.map((x) => x.projectName),
      [projects[0].name, projects[1].name],
    );
    assert.deepEqual(sharedName.items[1].addresses, []);
    assert.deepEqual((await read({ projectId: b.project_id, tag: 'tag-00' })).items, []);
    assert.equal((await read({ q: '%', tag: 'tag-00' })).total, 1);
    const [card] = (await read({ q: 'main_100%' })).items;
    assert.equal(card.favorite, false);
    assert.deepEqual(
      card.addresses.map((x) => [x.id, x.url]),
      [
        [mainId, 'https://intranet.test:8443/app'],
        [docsId, 'https://docs.test/'],
      ],
    );
    assert.equal((await read({ q: 'placeholder' })).total, 0);
    await viewer.put(path + '/favorites/' + hidden).expect(404);
    const when = Date.now();
    const sample: AddressProbeSummary = {
      url: 'https://intranet.test:8443/app',
      serverId: null,
      locationName: '管理端',
      revision: 1,
      status: 'UP',
      category: null,
      checkedAt: when,
      lastSuccessAt: when,
      failureSince: null,
      httpStatus: 200,
      latencyMs: 17,
      certExpiresAt: when + 86400000,
      certificateWarningDays: 30,
    };
    await db
      .insertInto('address_probes')
      .values({
        address_id: mainId,
        enabled: 1,
        revision: 1,
        server_id: null,
        interval_seconds: 300,
        failure_threshold: 3,
        certificate_days: 30,
        next_at: when + 300000,
        lease: null,
        lease_until: 0,
        current_json: JSON.stringify(sample),
      })
      .execute();
    assert.deepEqual((await read({ projectId: a.project_id })).items[0].addresses[0].probe, sample);
    const fav = path + '/favorites/' + a.id;
    await Promise.all([viewer.put(fav).expect(200), viewer.put(fav).expect(200)]);
    assert.deepEqual(
      (await read({ favorites: 'true' })).items.map((x) => [x.id, x.favorite]),
      [[a.id, true]],
    );
    assert.deepEqual((await read({ favorites: 'true' }, admin)).items, []);
    assert.deepEqual((await read({ favorites: 'true' })).items[0].addresses[0].probe, sample);
    await viewer.delete(fav).expect(200);
    assert.equal((await read({ favorites: 'true' })).total, 0);
    await viewer.put(fav).expect(200);
    await admin.delete(fav).expect(200);
    assert.equal((await read({ favorites: 'true' })).total, 1);
    await db.updateTable('services').set({ name: '新后台' }).where('id', '=', a.id).execute();
    await db
      .updateTable('service_addresses')
      .set({ position: 2 })
      .where('id', '=', mainId)
      .execute();
    await db
      .updateTable('servers')
      .set({ host: 'updated.test' })
      .where('id', '=', hostId)
      .execute();
    const [renamed] = (await read({ favorites: 'true' })).items;
    assert.equal(renamed.name, '新后台');
    assert.equal(renamed.addresses[0].probe, undefined);
    assert.equal(renamed.addresses[1].probe?.status, 'PENDING');
    assert.equal(renamed.addresses[1].probe?.lastSuccessAt, null);
    assert.deepEqual(
      renamed.addresses.map((x) => [x.id, x.url]),
      [
        [docsId, 'https://docs.test/'],
        [mainId, 'https://updated.test:8443/app'],
      ],
    );
    await db.updateTable('services').set({ archived_at: 2 }).where('id', '=', a.id).execute();
    assert.equal((await read({ favorites: 'true' })).total, 0);
    assert.equal((await read({ q: 'API docs' })).total, 0);
    await viewer.put(fav).expect(404);
    await viewer.put(path + '/favorites/' + b.id).expect(200);
    await db
      .updateTable('projects')
      .set({ deleted_at: 3 })
      .where('id', '=', b.project_id)
      .execute();
    assert.equal((await read({ favorites: 'true' })).total, 0);
    assert.equal((await options('projects', { q: projects[1].name })).total, 0);
    assert.equal((await options('tags', { q: 'tag-01' })).total, 0);
    await viewer.delete(fav).expect(200);
    await db.updateTable('users').set({ status: 'DISABLED' }).where('id', '=', viewerId).execute();
    await viewer.get(path).expect(401);
    await viewer.put(path + '/favorites/' + services[2].id).expect(401);
  } finally {
    await app.close();
  }
}
test('SQLite service portal paginates visible services and keeps favorites personal across renames and address edits', () =>
  checkPortal());
test(
  'PostgreSQL service portal paginates visible services and keeps favorites personal across renames and address edits',
  { skip: !postgresTestUrl },
  () => withIsolatedPostgres(postgresTestUrl!, checkPortal),
);
