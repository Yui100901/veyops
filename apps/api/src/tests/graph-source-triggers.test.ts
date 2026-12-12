import 'reflect-metadata';
import assert from 'node:assert/strict';
import { createHmac, randomBytes } from 'node:crypto';
import { mkdtemp, rm } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { test, type TestContext } from 'node:test';
import { Test } from '@nestjs/testing';
import type { NestExpressApplication } from '@nestjs/platform-express';
import request from 'supertest';
import type { GraphCheckoutEvent } from '../modules/projects/repository-metadata.service';
import { withIsolatedPostgres } from './helpers/isolated-postgres';
import { flowTarget } from './helpers/flow-target';
import { TaskWorkerService } from '../modules/tasks/task-worker.service';
import { SshService } from '../infrastructure/ssh/ssh.service';

const a = 'a'.repeat(40);
const b = 'b'.repeat(40);
const ref = 'refs/heads/review-alt';
const cloneUrl = 'https://git.example.test/team/demo.git';

async function verify(t: TestContext, databaseUrl?: string) {
  const dir = await mkdtemp(join(tmpdir(), 'veyops-graph-source-'));
  const password = randomBytes(24).toString('hex');
  Object.assign(process.env, {
    DATABASE_CLIENT: databaseUrl ? 'postgres' : 'sqlite',
    ...(databaseUrl && { DATABASE_URL: databaseUrl }),
    DATABASE_PATH: join(dir, 'test.db'),
    DATA_DIR: dir,
    ENCRYPTION_KEY: randomBytes(32).toString('hex'),
    ADMIN_PASSWORD: password,
    WORKER_ENABLED: 'false',
  });
  const { AppModule } = await import('../app.module.js');
  const { configureApp } = await import('../bootstrap.js');
  const { DatabaseService } = await import('../core/database/database.service.js');
  const { RepositoryMetadataService } =
    await import('../modules/projects/repository-metadata.service.js');
  const { GraphTriggersService } =
    await import('../modules/execution-graphs/graph-triggers.service.js');
  const { GraphRunnerService } =
    await import('../modules/execution-graphs/graph-runner.service.js');
  const { CredentialsService } = await import('../modules/credentials/credentials.service.js');
  const { AuditService } = await import('../modules/audit/audit.service.js');
  const { TaskHandlerRegistry } = await import('../modules/tasks/task-handler.registry.js');
  const app = (
    await Test.createTestingModule({ imports: [AppModule] }).compile()
  ).createNestApplication<NestExpressApplication>({ logger: false, rawBody: true });
  try {
    configureApp(app);
    await app.init();
    const api = request.agent(app.getHttpServer());
    const publicApi = request(app.getHttpServer());
    const prefix = '/api/v1';
    await api
      .post(prefix + '/auth/login')
      .send({ username: 'root', password })
      .expect(201);
    const database = app.get(DatabaseService);
    const metadata = app.get(RepositoryMetadataService);
    const make = async (path: string, body: unknown) =>
      (
        await api
          .post(path)
          .send(body as object)
          .expect(201)
      ).body.data;
    const project = await make(prefix + '/projects', {
      name: 'Source trigger',
      slug: 'source-trigger',
    });
    const scope = prefix + '/projects/' + project.id;
    const serverId = await flowTarget(api, true);
    t.mock.method(metadata, 'refreshBranches', async () => ({
      defaultBranch: 'main',
      branches: [
        { name: 'main', sha: a },
        { name: 'review-alt', sha: b },
      ],
    }));
    const repository = await make(scope + '/repositories', { name: 'Demo source', cloneUrl });
    const secondary = await make(scope + '/repositories', {
      name: 'Secondary source',
      cloneUrl: 'https://git.example.test/team/secondary.git',
    });
    let head = a;
    let unavailable = false;
    t.mock.method(metadata, 'branchHeads', async () => {
      if (unavailable) return new Map();
      return new Map([['review-alt', head]]);
    });
    const seen: { repositoryId: string; mode: string; branch?: string; requestedSha?: string }[] =
      [];
    t.mock.method(
      metadata,
      'planGraphCheckout',
      async (
        _projectId: string,
        input: {
          repositoryId: string;
          mode: string;
          branch?: string;
          commitSha?: string;
          event?: GraphCheckoutEvent;
        },
      ) => {
        const source = input.repositoryId === repository.id ? repository : secondary;
        const branch = input.mode === 'BRANCH' ? (input.branch ?? 'main') : undefined;
        const selectedRef = branch ? 'refs/heads/' + branch : input.commitSha;
        const event =
          input.event?.repositoryId === source.id && input.event?.ref === selectedRef
            ? input.event
            : undefined;
        seen.push({
          repositoryId: input.repositoryId,
          mode: input.mode,
          branch,
          requestedSha: event?.commitSha ?? input.commitSha,
        });
        return {
          repositoryId: source.id,
          repositoryName: source.name,
          commitSha:
            event?.commitSha ??
            input.commitSha ??
            (source.id === repository.id ? head : 'c'.repeat(40)),
          ref: selectedRef,
          branch,
          ...(event && { eventPinned: true }),
          fullClone: false,
          access: { clone_url: source.cloneUrl, credential_id: null },
        };
      },
    );
    const graphPath = scope + '/execution-graph';
    const rules = graphPath + '/triggers';
    const graph = (await api.get(graphPath).expect(200)).body.data;
    const { BuildsService } = await import('../modules/builds/builds.service.js');
    t.mock.method(BuildsService, 'automaticManagerSocket', async () => '/tmp/fixture-build.sock');
    const draft = (
      await api
        .put(graphPath + '/draft')
        .send({
          expectedRevision: graph.revision,
          definition: {
            canvas: {
              model: 'FLOW_V2',
              nodes: [
                {
                  id: 'flow',
                  type: 'START',
                  name: '开始',
                  start: {
                    execution: { serverId },
                    sources: [
                      {
                        id: 'watched',
                        repositoryId: repository.id,
                        ref: { kind: 'BRANCH', value: 'review-alt' },
                      },
                      {
                        id: 'secondary',
                        repositoryId: secondary.id,
                        ref: { kind: 'BRANCH', value: 'main' },
                      },
                    ],
                  },
                },
                {
                  id: 'code',
                  type: 'CHECKOUT',
                  name: '主仓库',
                },
                { id: 'end', type: 'END', name: '结束' },
              ],
              edges: [
                { from: 'flow', to: 'code' },
                { from: 'code', to: 'end' },
              ],
              endpoints: [{ startId: 'flow', endId: 'end' }],
              templates: [],
            },
          },
        })
        .expect(200)
    ).body.data;
    const draftHook = await make(rules, {
      kind: 'WEBHOOK',
      name: 'Draft receiver',
      flowId: 'flow',
      enabled: false,
      webhookProtocol: 'BEARER',
      repositoryId: repository.id,
      sourceId: 'watched',
      ref,
    });
    assert.match(draftHook.secret, /^[A-Za-z0-9_-]{40,}$/);
    const disabledTest = await publicApi
      .post(draftHook.receivePath + '/test')
      .set('Authorization', 'Bearer ' + draftHook.secret)
      .send({ eventId: 'unpublished-test', ref, commitSha: a })
      .expect(202);
    assert.equal(disabledTest.body.data.status, 'TESTED', JSON.stringify(disabledTest.body.data));
    assert.equal(disabledTest.body.data.runId, null);
    const version = (await make(graphPath + '/publish', { expectedRevision: draft.revision }))
      .publishedVersion;
    const common = {
      name: 'Watch source',
      flowId: 'flow',
      version,
      enabled: true,
      repositoryId: repository.id,
      sourceId: 'watched',
    };
    const poll = await make(rules, {
      ...common,
      kind: 'CRON',
      cronMode: 'POLL',
      cron: '* * * * *',
      timeZone: 'UTC',
    });
    const hooks = await make(rules, { ...common, kind: 'WEBHOOK', webhookProtocol: 'GITEA' });
    const generic = await make(rules, { ...common, kind: 'WEBHOOK', webhookProtocol: 'BEARER' });
    const registered = (await api.get(rules).expect(200)).body.data;
    assert.ok(!JSON.stringify(registered).includes(hooks.secret));
    assert.equal(registered.find(({ id }: { id: string }) => id === poll.id).resolvedRef, ref);
    const service = app.get(GraphTriggersService);
    const competitor = new GraphTriggersService(
      database,
      app.get(GraphRunnerService),
      app.get(CredentialsService),
      app.get(AuditService),
      app.get(TaskHandlerRegistry),
      metadata,
    );
    const pollNow = async () => {
      const now = Date.now();
      await database.db
        .updateTable('execution_graph_triggers')
        .set({ next_at: now - 1 })
        .where('id', '=', poll.id)
        .execute();
      // Concurrent workers initially read the same due rule and commit state.
      await Promise.all([service.tick(now), competitor.tick(now)]);
    };
    const events = async (id: string) =>
      (await api.get(rules + '/' + id + '/events').expect(200)).body.data;
    await t.test(
      'a blocked Git poll allows an unrelated host to claim work and cancels on shutdown',
      async (subtest) => {
        const worker = app.get(TaskWorkerService);
        const secondHost = await flowTarget(api, false, '127.0.0.2');
        const due = Date.now() - 1;
        await database.db
          .updateTable('execution_graph_triggers')
          .set({ next_at: due })
          .where('id', '=', poll.id)
          .execute();
        let openGate!: () => void;
        const gate = new Promise<void>((resolve) => {
          openGate = resolve;
        });
        let gitSignal: AbortSignal | undefined;
        let gitStartedAt: number | undefined;
        const probe = subtest.mock.method(
          metadata,
          'branchHeads',
          async (
            _project: string,
            _repo: string,
            _branches: string[],
            _access: unknown,
            signal?: AbortSignal,
          ) => {
            gitSignal = signal;
            gitStartedAt = performance.now();
            await gate;
            return new Map([['review-alt', head]]);
          },
        );
        subtest.mock.method(app.get(SshService), 'execute', async (target: { id: string }) => {
          assert.equal(target.id, secondHost);
          return { exitCode: 0 };
        });
        // The gate is released even on regression, so a failing test can shut down cleanly.
        const firstTick = worker.tick();
        try {
          const deadline = Date.now() + 5_000;
          while (gitStartedAt === undefined && Date.now() < deadline)
            await new Promise((resolve) => setTimeout(resolve, 5));
          assert.ok(gitStartedAt !== undefined, 'the due repository must enter its read');
          const ids: string[] = [];
          for (let index = 0; index < 8; index++) {
            const task = await make(prefix + '/commands/execute', {
              confirmed: true,
              serverIds: [secondHost],
              command: 'hostname',
            });
            ids.push(task.id);
          }
          const rows = () =>
            database.db
              .selectFrom('tasks')
              .select(['available_at', 'started_at', 'status', 'attempt_count'])
              .where('id', 'in', ids)
              .execute();
          let completed = await rows();
          const claimDeadline = Date.now() + 5_000;
          while (
            completed.some((task) => task.status !== 'SUCCESS') &&
            Date.now() < claimDeadline
          ) {
            void worker.tick();
            await new Promise((resolve) => setTimeout(resolve, 5));
            completed = await rows();
          }
          assert.equal(
            probe.mock.callCount(),
            1,
            'successive ticks must share the one in-flight scan',
          );
          assert.ok(
            completed.every((task) => task.status === 'SUCCESS' && task.attempt_count === 1),
            'manual commands must complete before the unrelated Git read is released',
          );
          const waits = completed
            .map((task) => task.started_at! - task.available_at)
            .sort((x, y) => x - y);
          subtest.diagnostic(
            `manual claim p95=${waits[Math.ceil(waits.length * 0.95) - 1]}ms over ${waits.length} tasks; Git poll held for ${Math.round(performance.now() - gitStartedAt)}ms`,
          );
          const stopping = worker.shutdown();
          assert.equal(gitSignal?.aborted, true);
          openGate();
          await stopping;
          const rule = await database.db
            .selectFrom('execution_graph_triggers')
            .select(['next_at', 'source_checked_at'])
            .where('id', '=', poll.id)
            .executeTakeFirstOrThrow();
          assert.equal(rule.next_at, due);
          assert.equal(rule.source_checked_at, null);
          assert.deepEqual(await events(poll.id), []);
        } finally {
          openGate();
          await firstTick;
          await worker.shutdown();
        }
      },
    );
    await pollNow();
    await pollNow();
    assert.deepEqual(await events(poll.id), []);
    unavailable = true;
    await pollNow();
    const failure = (await events(poll.id))[0];
    assert.equal(failure.status, 'REJECTED');
    const observed = (await api.get(rules).expect(200)).body.data.find(
      ({ id }: { id: string }) => id === poll.id,
    ).observation;
    assert.equal(observed.commitSha, a);
    assert.match(observed.error, /远端分支/);
    unavailable = false;
    head = b;
    await pollNow();
    const pollEvents = await events(poll.id);
    const changes = pollEvents.filter(({ status }: { status: string }) => status === 'QUEUED');
    assert.equal(changes.length, 1, JSON.stringify(pollEvents));
    assert.equal(changes[0].metadata.commitSha, b);
    assert.equal(changes[0].metadata.previousCommitSha, a);
    assert.ok(
      seen.some(
        (item) =>
          item.repositoryId === repository.id &&
          item.branch === 'review-alt' &&
          item.requestedSha === b,
      ),
    );
    assert.ok(!seen.some((item) => item.repositoryId === secondary.id && item.requestedSha === b));
    const delivered = (
      eventId: string,
      commitSha: string,
      pushRef = ref,
      repositoryUrl = cloneUrl,
      options: { test?: boolean; invalid?: boolean; normalized?: boolean } = {},
    ) => {
      const raw =
        JSON.stringify(
          {
            ref: pushRef,
            after: commitSha,
            repository: { full_name: 'team/demo', clone_url: repositoryUrl },
            commits: [{ message: 'large native payload ' + 'a'.repeat(140_000) }],
          },
          null,
          2,
        ) + '\n';
      return publicApi
        .post(hooks.receivePath + (options.test ? '/test' : ''))
        .set('X-Gitea-Delivery', eventId)
        .set('X-Gitea-Event', 'push')
        .set(
          'X-Gitea-Signature',
          options.invalid
            ? 'a'.repeat(64)
            : createHmac('sha256', hooks.secret)
                .update(options.normalized ? JSON.stringify(JSON.parse(raw)) : raw)
                .digest('hex'),
        )
        .type('json')
        .send(raw);
    };
    await delivered('bad-sig', b, ref, cloneUrl, { invalid: true }).expect(401);
    await delivered('normalized', b, ref, cloneUrl, { normalized: true }).expect(401);
    assert.equal(
      (await delivered('filter-ref', b, 'refs/heads/other').expect(202)).body.data.status,
      'IGNORED',
    );
    assert.equal(
      (
        await delivered('filter-repo', b, ref, 'https://git.example.test/team/other.git').expect(
          202,
        )
      ).body.data.status,
      'IGNORED',
    );
    assert.equal(
      (await delivered('delete-ref', '0'.repeat(40)).expect(202)).body.data.status,
      'IGNORED',
    );
    const tested = (await delivered('testing', b, ref, cloneUrl, { test: true }).expect(202)).body
      .data;
    assert.equal(tested.status, 'TESTED');
    assert.equal(tested.runId, null);
    const shared = (await delivered('poll-won', b).expect(202)).body.data;
    assert.equal(shared.duplicateOf, changes[0].id);
    assert.equal(shared.runId, changes[0].runId);
    assert.equal((await delivered('poll-won', b).expect(202)).body.data.id, shared.id);
    head = a;
    const pushed = (await delivered('rollback', a).expect(202)).body.data;
    assert.equal(pushed.status, 'PENDING');
    await service.tick();
    await pollNow();
    assert.equal(
      (await events(hooks.id)).find(({ id }: { id: string }) => id === pushed.id).status,
      'QUEUED',
    );
    assert.equal(
      (await events(poll.id)).filter(
        ({ duplicateOf }: { duplicateOf?: string }) => duplicateOf === pushed.id,
      ).length,
      1,
    );
    assert.equal((await delivered('poll-won', b).expect(202)).body.data.id, shared.id);
    assert.equal((await delivered('stale-after', b).expect(202)).body.data.status, 'IGNORED');
    const rotate = await make(rules + '/' + generic.id + '/rotate-secret', {});
    assert.notEqual(rotate.secret, generic.secret);
    const bearer = (token: string) =>
      publicApi
        .post(generic.receivePath)
        .set('Authorization', 'Bearer ' + token)
        .send({ eventId: 'generic-after-rotate', ref, commitSha: b });
    await bearer(generic.secret).expect(401);
    await publicApi
      .post(generic.receivePath)
      .set('Authorization', 'Bearer ' + rotate.secret)
      .send({ eventId: 'invalid-generic', ref, commitSha: 'bad' })
      .expect(400);
    head = b;
    const accepted = (await bearer(rotate.secret).expect(202)).body.data;
    assert.equal(accepted.status, 'PENDING');
    assert.equal((await bearer(rotate.secret).expect(202)).body.data.id, accepted.id);
    assert.ok(
      !(await events(hooks.id)).some(({ eventId }: { eventId: string }) => eventId === 'bad-sig'),
    );

    const latest = (await api.get(graphPath).expect(200)).body.data;
    const simplified = (
      await api
        .put(graphPath + '/draft')
        .send({
          expectedRevision: latest.revision,
          definition: {
            canvas: {
              model: 'FLOW_V2',
              nodes: [
                {
                  id: 'simple-start',
                  type: 'START',
                  name: '开始两路检出',
                  start: {
                    execution: { serverId },
                    sources: [
                      {
                        id: 'selected',
                        repositoryId: repository.id,
                        ref: { kind: 'BRANCH', value: 'review-alt' },
                      },
                      {
                        id: 'independent',
                        repositoryId: secondary.id,
                        ref: { kind: 'BRANCH', value: 'main' },
                      },
                    ],
                  },
                },
                { id: 'simple-checkout', type: 'CHECKOUT', name: '检出' },
                { id: 'simple-end', type: 'END', name: '结束' },
              ],
              edges: [
                { from: 'simple-start', to: 'simple-checkout' },
                { from: 'simple-checkout', to: 'simple-end' },
              ],
              endpoints: [{ startId: 'simple-start', endId: 'simple-end' }],
              templates: [],
            },
          },
        })
        .expect(200)
    ).body.data;
    for (const rule of [poll, hooks, generic])
      await api
        .patch(rules + '/' + rule.id)
        .send({
          ...common,
          kind: rule.kind,
          cronMode: rule.cronMode,
          cron: rule.cron,
          timeZone: rule.timeZone,
          webhookProtocol: rule.webhookProtocol,
          enabled: false,
        })
        .expect(200);
    const simpleVersion = (
      await make(graphPath + '/publish', { expectedRevision: simplified.revision })
    ).publishedVersion;
    const signatureSecret = randomBytes(32).toString('hex');
    const signatureCredential = await make(prefix + '/credentials', {
      name: 'V2 signatures',
      type: 'CUSTOM_SECRET',
      secret: { value: signatureSecret },
    });
    const settings = {
      name: 'V2 signed checkout',
      enabled: true,
      flowId: 'simple-start',
      kind: 'WEBHOOK',
      webhookProtocol: 'SIGNED',
      credentialId: signatureCredential.id,
      version: simpleVersion,
    };
    const missingSource = (
      await api
        .post(rules + '/preflight')
        .send(settings)
        .expect(200)
    ).body.data;
    assert.equal(missingSource.eligible, false);
    assert.match(missingSource.issue.message, /开始节点源码项/);
    const scoped = await make(rules, { ...settings, sourceId: 'selected' });
    assert.equal(scoped.sourceId, 'selected');
    const sendScoped = async (eventId: string, repositoryId: string, gitRef: string) => {
      const raw = JSON.stringify({ repositoryId, ref: gitRef, commitSha: head });
      const time = String(Math.floor(Date.now() / 1000));
      const signature =
        'sha256=' +
        createHmac('sha256', signatureSecret)
          .update(time + '.' + eventId + '.' + raw)
          .digest('hex');
      return (
        await publicApi
          .post(scoped.receivePath)
          .type('json')
          .set('x-veyops-timestamp', time)
          .set('x-veyops-delivery', eventId)
          .set('x-veyops-signature', signature)
          .send(raw)
          .expect(202)
      ).body.data;
    };
    assert.equal((await sendScoped('other-repo', secondary.id, ref)).status, 'IGNORED');
    assert.equal(
      (await sendScoped('other-ref', repository.id, 'refs/heads/main')).status,
      'IGNORED',
    );
    const scopedEvent = await sendScoped('scoped-push', repository.id, ref);
    assert.equal(scopedEvent.status, 'PENDING');
    assert.equal(scopedEvent.metadata.sourceId, 'selected');
    assert.equal((await sendScoped('scoped-push', repository.id, ref)).id, scopedEvent.id);
    seen.length = 0;
    await service.tick();
    const scopedEvents = await events(scoped.id);
    assert.equal(
      scopedEvents.find(({ id }: { id: string }) => id === scopedEvent.id).status,
      'QUEUED',
      JSON.stringify(scopedEvents),
    );
    assert.ok(seen.some((entry) => entry.branch === 'review-alt' && entry.requestedSha === head));
    assert.ok(seen.some((entry) => entry.branch === 'main' && entry.requestedSha === undefined));
    assert.ok(!seen.some((entry) => entry.branch === 'main' && entry.requestedSha));
  } finally {
    await app.close();
    await rm(dir, { recursive: true, force: true });
  }
}

test('SQLite source triggers authenticate providers and observe each ref change once', (t) =>
  verify(t));
test(
  'PostgreSQL source triggers deduplicate a branch observation across workers and providers',
  { skip: !process.env.VEYOPS_TEST_POSTGRES_URL },
  (t) => withIsolatedPostgres(process.env.VEYOPS_TEST_POSTGRES_URL!, (url) => verify(t, url)),
);
