import { writeFile as writeFixture } from 'node:fs/promises';
import { composeEngineFixture,fixtureSftp,fixtureCompose } from './helpers/compose-engine-fixture';
import { Readable } from 'node:stream';
import 'reflect-metadata';
import { test } from 'node:test';
import assert from 'node:assert/strict';
import { randomUUID } from 'node:crypto';
import { spawnSync } from 'node:child_process';
import { existsSync } from 'node:fs';
import { mkdtemp, mkdir, rm } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { ConflictException } from '@nestjs/common';
import {
  SshExecutionError,
  SshService,
  type SshOptions,
  type SshTarget,
} from '../infrastructure/ssh/ssh.service';
import type { ProcessRunnerService } from '../infrastructure/build-runner/process-runner.service';
import { BuildCommandError, BuildsService } from '../modules/builds/builds.service';
import { ArtifactsService } from '../modules/artifacts/artifacts.service';
import type { CredentialsService } from '../modules/credentials/credentials.service';
import type { RegistriesService } from '../modules/registries/registries.service';
import {
  DeploymentsService,
  type DeploymentHealth,
} from '../modules/deployments/deployments.service';
import { deploymentLock, planDeploymentLock } from '../modules/deployments/deployment-lock';
import { PipelineExecutor } from '../modules/pipelines/pipeline-executor.service';
import { PipelineDefinitionDto } from '../modules/pipelines/pipeline.dto';
import type { PipelineArtifact, PipelineSnapshot } from '../modules/pipelines/pipeline.types';
import type { TaskExecutionContext, TaskRecord, TaskStatus } from '../modules/tasks/tasks.types';

const target: SshTarget = {
  id: randomUUID(),
  name: 'isolated-test-host',
  host: 'example.invalid',
  port: 22,
  username: 'deploy',
  credentialId: randomUUID(),
  hostKeyFingerprint: 'a'.repeat(64),
};

function fixtureShell() {
  if (process.platform === 'linux') return 'sh';
  const gitBash = join(process.env.ProgramFiles ?? 'C:\\Program Files', 'Git', 'bin', 'bash.exe');
  if (process.platform === 'win32' && existsSync(gitBash)) return gitBash;
  return undefined;
}

function snapshot(): PipelineSnapshot {
  return {
    mode: 'DEPLOY',
    runId: randomUUID(),
    pipelineId: randomUUID(),
    pipelineVersionId: randomUUID(),
    projectId: randomUUID(),
    serviceId: randomUUID(),
    environmentId: randomUUID(),
    targetId: randomUUID(),
    commitSha: 'a'.repeat(40),
    repository: { url: 'https://example.invalid/test.git', credentialId: null },
    definition: {
      ...new PipelineDefinitionDto(),
      repositoryId: randomUUID(),
      deployPath: '/tmp/isolated-test-release',
      healthCheckCommand: 'test -f candidate-health-marker',
    },
    variables: {},
    secretVariables: {},
  };
}

function task(snapshot: PipelineSnapshot): TaskRecord {
  return {
    id: randomUUID(),
    type: 'PIPELINE',
    name: 'publication fixture',
    payload: {
      targets: [target],
      steps: [],
      strategy: 'SEQUENTIAL',
      failurePolicy: 'CONTINUE',
      maxParallel: 1,
      timeout: 30,
      pipeline: snapshot,
    },
  };
}

function fixture(
  remote: (command: string, options?: SshOptions) => Promise<number | void>,
  actualBuilds = false,
  rollbackCandidate?: {
    id: string;
    artifactId: string;
    snapshot: PipelineSnapshot;
    releaseKey: string;
  },
  activeSnapshot?: PipelineSnapshot,
  sourceReview?: (snapshot: PipelineSnapshot) => void,
) {
  const commands: string[] = [];
  const logs: string[] = [];
  const statuses: TaskStatus[] = [];
  const targetResults: { exitCode: number | null; error?: string }[] = [];
  const artifacts: Omit<PipelineArtifact, 'id'>[] = [];
  const deployments: { status: string; health: DeploymentHealth }[] = [];
  const releaseSnapshots: PipelineSnapshot[] = [];
  const steps: { key?: string; status?: TaskStatus; exitCode?: number | null; error?: string }[] =
    [];
  let deploymentsStarted = 0;
  const fakeBuilds = {
    resolveVariables: async () => ({ values: {}, secrets: [] }),
    remoteCheckout: async () => undefined,
    remoteBuild: async () => undefined,
    remoteCapture: async (_target: SshTarget, command: string) =>
      command.startsWith('readlink --')
        ? `releases/${activeSnapshot?.releaseKey ?? rollbackCandidate?.releaseKey}`
        : `VEYOPS_ARTIFACT:${'c'.repeat(64)}:1`,
    remote: async (_: SshTarget, command: string) => {
      commands.push(command);
      await remote(command);
    },
    retainRemoteArchive: async () => '/test-artifacts/fixture.tar.gz',
    errorKind: (error: unknown) => (error instanceof SshExecutionError ? error.kind : 'FAILED'),
  } as unknown as BuildsService;
  const fixtureImageId = 'sha256:' + 'a'.repeat(64);
  const runtime = composeEngineFixture(fixtureImageId);
  const pushed=new Map<string,string>();
  const ssh = {
    withSftp:fixtureSftp,
    download:async (_target:unknown,_remote:string,local:string)=>writeFixture(local,fixtureCompose),
    withDocker: async (_target:unknown,_opts:unknown,run:(engine:unknown)=>Promise<unknown>)=>run({
      signal:new AbortController().signal,
      json:async(path:string)=>{
        if(path==='/info') { if(await remote('API info')) throw Error('Docker Engine 连接失败');return {ID:'fixture-engine'}; }
        return runtime.read(path)??{Id:fixtureImageId};
      },
      stream:async(path:string,method:string,body?:Readable)=>{
        const response=await runtime.stream(path,method,body,async name=>{
          commands.push('API '+name);
          if(await remote('API '+name)) throw Error('端口占用');
        });
        if(response)return response;
        if(path.startsWith('/distribution/'))return Readable.from([JSON.stringify({Descriptor:{digest:pushed.get(decodeURIComponent(path.split('/')[2]).split(':').at(-1)!)}})]);
        const tag=new URL('http://fixture'+path).searchParams.get('tag')!;
        let events='';
        await remote('API push '+tag,{timeout:30,onData:line=>{events+=line;}});
        for(const line of events.trim().split('\n').filter(Boolean)){
          const aux=JSON.parse(line).aux;if(aux?.Tag===tag) pushed.set(tag,aux.Digest);
        }
        return Readable.from([Buffer.from(events)]);
      }
    }),
    execute: async (_: SshTarget, command: string, options: SshOptions) => {
      commands.push(command);
      let stdout = '';
      const exitCode = await remote(command, {
        ...options,
        onData: (text, stream) => {
          if (stream !== 'stderr') stdout += text;
          options.onData?.(text, stream);
        },
      });
      return { exitCode: exitCode ?? 0, ...(options.captureStdout && { stdout }) };
    },
    uploadContent: async () => undefined,
    upload: async () => undefined,
  } as unknown as SshService;
  const artifactService = {
    create: async (_: PipelineSnapshot, artifact: Omit<PipelineArtifact, 'id'>) => {
      artifacts.push(artifact);
      return { ...artifact, id: randomUUID() };
    },
    forDeployment: async (release: PipelineSnapshot) => ({
      id: release.deploymentArtifacts?.[0]?.id,
      localArchive: '/test-artifacts/fixture.tar.gz',
      checksum: 'c'.repeat(64),
    }),
  } as unknown as ArtifactsService;
  const deploymentService = {
    activeSnapshot: async () => activeSnapshot,
    assertApproval: async () => undefined,
    assertSourceReview: async (release: PipelineSnapshot) => sourceReview?.(release),
    markActivated: async () => undefined,
    start: async (release: PipelineSnapshot) => {
      deploymentsStarted++;
      releaseSnapshots.push(release);
      return randomUUID();
    },
    finish: async (_id: string, status: string, _artifactId: string, health: DeploymentHealth) => {
      deployments.push({ status, health });
      return true;
    },
    rollbackCandidate: async () => rollbackCandidate,
    assertGraphBuildGate: async () => undefined,
  } as unknown as DeploymentsService;
  const builds = actualBuilds
    ? new BuildsService(
        ssh,
        {} as ProcessRunnerService,
        {} as CredentialsService,
        {} as RegistriesService,
      )
    : fakeBuilds;
  return {
    run: async (record: TaskRecord, signal = new AbortController().signal) => {
      const context: TaskExecutionContext = {
        signal,
        log: (message) => {
          logs.push(message);
        },
        startTarget: async () => randomUUID(),
        finishTarget: async (_id, status, exitCode, error) => {
          statuses.push(status);
          targetResults.push({ exitCode, error });
        },
        startStep: async (_id, _server, step) => {
          steps.push({ key: step.key });
          return String(steps.length - 1);
        },
        finishStep: async (id, status, exitCode, error) => {
          Object.assign(steps[Number(id)], { status, exitCode, error });
        },
      };
      return new PipelineExecutor(builds, ssh, artifactService, deploymentService).execute(
        record,
        context,
      );
    },
    commands,
    artifacts,
    logs,
    statuses,
    targetResults,
    deployments,
    releaseSnapshots,
    steps,
    get deploymentsStarted() {
      return deploymentsStarted;
    },
  };
}

test('the shell acquires both locks atomically and rejects release by a different owner token', async (t) => {
  const linux = process.platform === 'linux';
  const shell = fixtureShell();
  if (!shell) {
    t.skip('requires Linux sh or Git Bash');
    return;
  }
  const directory = await mkdtemp(join(tmpdir(), 'veyops-deployment-lock-'));
  const privateNamespace = join(directory, 'locks');
  try {
    await mkdir(privateNamespace, { mode: 0o700 });
    const definition = snapshot();
    const first = await planDeploymentLock(definition);
    const second = await planDeploymentLock(definition);
    const otherScope = await planDeploymentLock({ ...definition, serviceId: randomUUID() });
    assert.deepEqual(first.paths, deploymentLock(definition).paths);
    // Redirect lock writes to the fixture. Git Bash emulates Windows mode bits, so supply
    // Linux stat results while exercising the actual mkdir, ownership token, and rmdir logic.
    const shellPath = privateNamespace.replace(/\\/g, '/');
    const windowsSetup = `
      stat() { case "$*" in */var/tmp) printf '%s\\n' 0:1777 ;; *) printf '%s:700\\n' "$(id -u)" ;; esac; }
      test() { if [ "$*" = '-d /var/tmp' ]; then return 0; fi; builtin test "$@"; }
    `;
    const run = (script: string) =>
      spawnSync(
        shell,
        [
          '-c',
          (linux ? '' : windowsSetup) +
            script.replaceAll('/var/tmp/.veyops-deployment-locks', shellPath),
        ],
        { encoding: 'utf8' },
      );
    assert.equal(run(first.acquire).status, 0);
    assert.equal(run(second.acquire).status, 75);
    assert.equal(run(otherScope.acquire).status, 75);
    assert.equal(run(second.release).status, 75);
    assert.equal(run(first.release).status, 0);
    assert.equal(run(otherScope.acquire).status, 0);
    assert.equal(run(otherScope.release).status, 0);
  } finally {
    // The fixture path is a direct child of the local temporary directory.
    await rm(directory, { recursive: true, force: true });
  }
});

test('deployment lock uses stable service/environment and path identities and unique ownership', () => {
  const first = snapshot();
  const redeploy = { ...first, runId: randomUUID(), pipelineId: randomUUID() };
  const otherService = { ...first, serviceId: randomUUID() };
  const otherPath = {
    ...first,
    definition: { ...first.definition, deployPath: '/tmp/another-path' },
  };
  const left = deploymentLock(first);
  const right = deploymentLock(redeploy);
  assert.equal(left.location, right.location);
  assert.notEqual(left.release, right.release);
  assert.ok(left.acquire.includes(first.runId));
  assert.equal(left.location.split('、')[1], deploymentLock(otherService).location.split('、')[1]);
  assert.equal(left.location.split('、')[0], deploymentLock(otherPath).location.split('、')[0]);
  assert.match(left.acquire, /mkdir -m 700/);
  assert.match(left.acquire, /test ! -L \/var\/tmp\/\.veyops-deployment-locks/);
  assert.match(left.release, /cat -- .+\/owner\).*rmdir --/);
  assert.doesNotMatch(left.release, /rm -rf/);
});

test('a conflicting publisher cannot activate until the first publisher finishes health checking', async () => {
  let locked = false;
  let enteredHealth!: () => void;
  let finishHealth!: () => void;
  const inHealth = new Promise<void>((resolve) => {
    enteredHealth = resolve;
  });
  const healthResult = new Promise<void>((resolve) => {
    finishHealth = resolve;
  });
  const environment = fixture(async (command) => {
    if (command.includes('Reject alias paths')) {
      if (locked) throw new BuildCommandError(75, 'busy');
      locked = true;
    } else if (command.includes('rmdir --') && command.includes('cat --')) locked = false;
    if (command.includes('candidate-health-marker')) {
      enteredHealth();
      await healthResult;
    }
  });
  const release = snapshot();
  const first = environment.run(task(release));
  try {
    await inHealth;
    await environment.run(task({ ...release, runId: randomUUID() }));
    assert.deepEqual(environment.statuses, ['FAILED']);
    assert.equal(environment.deploymentsStarted, 1);
    assert.equal(environment.commands.filter((command) => command.includes('mv -Tf')).length, 1);
    assert.equal(locked, true);
    assert.ok(environment.logs.some((line) => line.includes('已有发布锁')));
  } finally {
    finishHealth();
    await first;
  }
  assert.equal(locked, false);
  assert.deepEqual(environment.deployments, [{ status: 'SUCCESS', health: 'HEALTHY' }]);
  assert.deepEqual(environment.statuses, ['FAILED', 'SUCCESS']);
});

test('known health failure records the failed release and unlocks without automatically rolling back', async () => {
  const environment = fixture(async (command) => {
    if (command.includes('candidate-health-marker')) throw new BuildCommandError(1, 'check failed');
  });
  await environment.run(task(snapshot()));
  assert.deepEqual(environment.deployments, [{ status: 'FAILED', health: 'FAILED' }]);
  assert.deepEqual(environment.statuses, ['FAILED']);
  assert.equal(environment.commands.filter((command) => command.includes('mv -Tf')).length, 1);
  assert.equal(environment.commands.filter((command) => command.includes('rmdir --')).length, 2);
  assert.ok(
    environment.steps.some((step) => step.key === 'HEALTH_CHECK' && step.status === 'FAILED'),
  );
});

test('an interrupted health check records an unknown health result and keeps the lock', async () => {
  const release = snapshot();
  release.releasePolicy = {
    requireApproval: false,
    rollbackMode: 'PREVIOUS_HEALTHY',
    healthCheck: { attempts: 3, intervalSeconds: 0, timeoutSeconds: 4 },
  };
  const environment = fixture(async (command) => {
    if (command.includes('candidate-health-marker'))
      throw new SshExecutionError('timed out', 'TIMED_OUT');
  });
  await environment.run(task(release));
  assert.deepEqual(environment.deployments, [{ status: 'NEEDS_ATTENTION', health: 'UNKNOWN' }]);
  assert.equal(environment.commands.filter((command) => command.includes('rmdir --')).length, 1);
  assert.equal(
    environment.commands.filter((command) => command.includes('candidate-health-marker')).length,
    1,
  );
  assert.ok(environment.steps.every((step) => step.key !== 'ROLLBACK'));
});

test('release health checks retry known HTTP failures and hold ownership until readiness', async () => {
  const release = snapshot();
  release.definition.healthCheckCommand = '';
  release.releasePolicy = {
    requireApproval: false,
    rollbackMode: 'OFF',
    healthCheck: {
      httpUrl: 'http://127.0.0.1:8080/health',
      attempts: 3,
      intervalSeconds: 0,
      timeoutSeconds: 4,
    },
  };
  let checks = 0;
  const environment = fixture(async (command) => {
    if (command.includes('curl --disable')) {
      assert.match(command, /--max-time 4.*'http:\/\/127\.0\.0\.1:8080\/health'/);
      if (++checks === 1) throw new BuildCommandError(22, 'not ready');
    }
  });
  await environment.run(task(release));
  assert.equal(checks, 2);
  assert.deepEqual(environment.deployments, [{ status: 'SUCCESS', health: 'HEALTHY' }]);
  assert.ok(environment.logs.some((line) => line.includes('第 1/3 次未通过')));
  const lastCheck = environment.commands
    .map((command) => command.includes('curl --disable'))
    .lastIndexOf(true);
  const releaseLock = environment.commands
    .map((command) => command.includes('rmdir --'))
    .lastIndexOf(true);
  assert.ok(releaseLock > lastCheck);
});

test('automatic rollback restores the archived release under the same lock', async () => {
  const release = snapshot();
  release.releasePolicy = {
    requireApproval: false,
    rollbackMode: 'PREVIOUS_HEALTHY',
    healthCheck: { attempts: 1, intervalSeconds: 0, timeoutSeconds: 5 },
  };
  const artifactId = randomUUID();
  const previous = {
    id: randomUUID(),
    artifactId,
    releaseKey: randomUUID(),
    snapshot: {
      ...release,
      mode: 'DEPLOY_ARTIFACT' as const,
      commitSha: 'b'.repeat(40),
      sourceBuildTaskId: randomUUID(),
      deploymentArtifacts: [{ id: artifactId, serverId: target.id }],
      definition: { ...release.definition, healthCheckCommand: 'test -f restored-health-marker' },
    },
  };
  const environment = fixture(
    async (command) => {
      if (command.includes('candidate-health-marker'))
        throw new BuildCommandError(1, 'check failed');
    },
    false,
    previous,
  );
  await environment.run(task(release));
  assert.deepEqual(environment.deployments, [
    { status: 'FAILED', health: 'FAILED' },
    { status: 'SUCCESS', health: 'HEALTHY' },
  ]);
  assert.deepEqual(environment.statuses, ['FAILED']);
  assert.equal(environment.releaseSnapshots[1].commitSha, previous.snapshot.commitSha);
  assert.equal(environment.releaseSnapshots[1].runId, release.runId);
  assert.equal(
    environment.commands.filter((command) => command.includes('Reject alias paths')).length,
    1,
  );
  assert.equal(environment.commands.filter((command) => command.includes('mv -Tf')).length, 2);
  assert.ok(
    environment.commands.map((command) => command.includes('rmdir --')).lastIndexOf(true) >
      environment.commands.findIndex((command) => command.includes('restored-health-marker')),
  );

  let sourceChecks = 0;
  const revokedDuringRestore = fixture(
    async (command) => {
      if (command.includes('candidate-health-marker'))
        throw new BuildCommandError(1, 'check failed');
    },
    false,
    previous,
    undefined,
    (restore) => {
      assert.deepEqual(
        restore.deploymentArtifacts?.map(({ id }) => id),
        [artifactId],
      );
      if (++sourceChecks === 2) throw new ConflictException('源码审核已撤销');
    },
  );
  await revokedDuringRestore.run(task(release));
  assert.equal(sourceChecks, 2);
  assert.equal(
    revokedDuringRestore.commands.filter((command) => command.includes('mv -Tf')).length,
    1,
  );
  assert.equal(revokedDuringRestore.statuses[0], 'NEEDS_ATTENTION');
  assert.match(revokedDuringRestore.targetResults[0]?.error ?? '', /源码审核已撤销/);
});

test('an unconfirmed activation keeps ownership and temporary files for investigation', async () => {
  const environment = fixture(async (command) => {
    if (command.includes('mv -Tf')) throw new SshExecutionError('disconnected', 'NEEDS_ATTENTION');
  });
  await environment.run(task(snapshot()));
  assert.deepEqual(environment.deployments, [{ status: 'NEEDS_ATTENTION', health: 'NOT_CHECKED' }]);
  assert.deepEqual(environment.statuses, ['NEEDS_ATTENTION']);
  assert.equal(environment.commands.filter((command) => command.includes('rmdir --')).length, 1);
  assert.equal(
    environment.commands.some((command) => command.startsWith('rm -rf')),
    false,
  );
  assert.ok(environment.logs.some((line) => line.includes('发布锁可能仍在')));
});

function imageSnapshot(): PipelineSnapshot {
  const config = snapshot();
  config.definition.artifactType = 'DOCKER_IMAGE';
  config.definition.imageRepository = 'test';
  config.registry = {
    registryUrl: 'registry.example.invalid',
    credentialId: null,
  };
  return config;
}

test('same-commit deployments build in different subdirectories and push and use their own digests', async () => {
  const testing = imageSnapshot();
  const staging = imageSnapshot();
  testing.definition.repoPath = 'apps/testing';
  testing.definition.deployPath += '-testing';
  staging.definition.repoPath = 'apps/staging';
  staging.definition.deployPath += '-staging';
  const first = task(testing);
  const second = task(staging);
  const tagOf = (command: string) => command.split(':').at(-1)!;
  const digests = new Map<string, string>();
  let buildCount = 0;
  let finishBuilds!: () => void;
  const buildsReady = new Promise<void>((resolve) => {
    finishBuilds = resolve;
  });
  const imagePrefix = 'registry.example.invalid/test@';
  const environment = fixture(async (command, options) => {
    if (command.startsWith('API build ')) {
      const tag = tagOf(command);
      const marker = command.includes(first.id) ? 'a' : 'b';
      digests.set(tag, 'sha256:' + marker.repeat(64));
      if (++buildCount === 2) finishBuilds();
      await buildsReady;
    } else if (command.includes(' push ')) {
      const tag = command.slice('API push '.length);
      options?.onData?.(
        JSON.stringify({ aux: { Tag: 'another-tag', Digest: 'sha256:' + 'c'.repeat(64) } }) + '\n',
        'stdout',
      );
      options?.onData?.(
        JSON.stringify({ aux: { Tag: tag, Digest: digests.get(tag) } }) + '\n',
        'stdout',
      );
    }
  }, true);
  await Promise.all([environment.run(first), environment.run(second)]);
  assert.deepEqual(environment.statuses, ['SUCCESS', 'SUCCESS']);
  assert.equal(digests.size, 2);
  for (const [record, marker] of [
    [first, 'a'],
    [second, 'b'],
  ] as const) {
    const artifact = environment.artifacts.find((a) => a.imageTag?.includes(record.id));
    const expected = 'sha256:' + marker.repeat(64);
    assert.equal(artifact?.imageDigest, expected);
    assert.equal(artifact.imageReference, imagePrefix + expected);
    const activation = environment.commands.find(
      (command) => command.startsWith('API start ') && command.includes(imagePrefix+expected),
    );
    assert.ok(activation?.includes(imagePrefix + expected));
  }
});

test('a push response without the current tag digest never starts a Compose release', async () => {
  const environment = fixture(async (command, options) => {
    if (command.includes(' push '))
      options?.onData?.(
        JSON.stringify({ aux: { Tag: 'another-tag', Digest: 'sha256:' + 'c'.repeat(64) } }) + '\n',
        'stdout',
      );
  }, true);
  await environment.run(task(imageSnapshot()));
  assert.deepEqual(environment.statuses, ['FAILED']);
  assert.match(environment.targetResults[0].error!, /本次标签的唯一镜像Digest/);
  assert.equal(environment.artifacts.length, 0);
  assert.ok(environment.commands.every((command) => !command.startsWith('API start ')));
});

test('Compose activation checks every pinned image and supports successful short-lived jobs', async () => {
  const { verifyComposeImages } = await import('../modules/pipelines/release-health.js');
  const id = 'a'.repeat(64);
  const imageId = 'sha256:' + 'b'.repeat(64);
  let actual = imageId,
    oneoff = 'False',
    status = 'running',
    code = 0;
  const engine = {
    json: async (path: string) => {
      if (path === '/info') return { ID: 'engine' };
      if (path.startsWith('/images/')) return { Id: imageId };
      if (path.startsWith('/containers/json?')) return [{ Id: id }];
      return {
        Id: id,
        Image: actual,
        Config: {
          Image: 'repo:run',
          Labels: {
            'com.docker.compose.project': 'demo',
            'com.docker.compose.service': 'app',
            'com.docker.compose.oneoff': oneoff,
          },
        },
        State: { Status: status, ExitCode: code },
      };
    },
  } as unknown as import('../infrastructure/docker/engine').DockerEngine;
  const verify = () =>
    verifyComposeImages(
      engine,
      'demo',
      ['app'],
      [{ imageReference: 'repo:run', imageId }],
      'engine',
    );
  assert.equal((await verify()).get('repo:run'), imageId);
  status = 'exited';
  await verify();
  code = 1;
  await assert.rejects(verify, /未成功启动/);
  code = 0;
  actual = 'sha256:' + 'c'.repeat(64);
  await assert.rejects(verify, /实际镜像/);
  actual = imageId;
  oneoff = 'True';
  await assert.rejects(verify, /没有启动/);
});

test('a failed Compose activation retains its exit code and lock with a port conflict check', async () => {
  const config = imageSnapshot();

  const environment = fixture(async (command, options) => {
    if (command.includes(' push ')) {
      const tag = command.slice('API push '.length);
      options?.onData?.(
        JSON.stringify({ aux: { Tag: tag, Digest: 'sha256:' + 'd'.repeat(64) } }) + '\n',
        'stdout',
      );
    }

    if (command.startsWith('API start ')) {
      options?.onData?.('Bind for 127.0.0.1:18765 failed: port is already allocated', 'stderr');
      return 1;
    }
  }, true);
  await environment.run(task(config));
  assert.deepEqual(environment.statuses, ['NEEDS_ATTENTION']);
  assert.deepEqual(environment.deployments, [{ status: 'NEEDS_ATTENTION', health: 'NOT_CHECKED' }]);
  assert.equal(environment.targetResults[0].exitCode, 1);
  assert.match(environment.targetResults[0].error!, /端口占用/);
  assert.ok(
    environment.steps.some(
      (step) =>
        step.key?.startsWith('DEPLOY') && step.status === 'NEEDS_ATTENTION' && step.exitCode === 1,
    ),
  );
  assert.equal(environment.commands.filter((command) => command.includes('rmdir --')).length, 1);
  assert.ok(environment.logs.some((line) => line.includes('已撤销本次切换')));
});

test('a dependency install failure stops before build and deployment and keeps stage and exit code', async () => {
  const config = snapshot();
  config.definition.installCommand = 'fixture-install-dependencies';
  config.definition.buildCommand = 'fixture-build';
  const environment = fixture(async (command, options) => {
    if (command.includes('fixture-install-dependencies')) {
      options?.onData?.('curl: (22) The requested URL returned error: 404', 'stderr');
      return 22;
    }
  }, true);
  await environment.run(task(config));
  assert.deepEqual(environment.statuses, ['FAILED']);
  assert.equal(environment.deploymentsStarted, 0);
  assert.equal(environment.targetResults[0].exitCode, 22);
  assert.match(environment.targetResults[0].error!, /安装依赖失败.*依赖源.*退出码 22/);
  assert.ok(environment.logs.some((line) => line.includes('returned error: 404')));
  assert.ok(!environment.commands.some((command) => command.includes('fixture-build')));
});

test('a missing build tool preserves its exit code without using stderr to choose task status', async () => {
  const config = snapshot();
  config.definition.buildCommand = 'go build ./...';
  const environment = fixture(async (command, options) => {
    if (command.includes('go build')) {
      options?.onData?.('sh: go: not found', 'stderr');
      return 127;
    }
  }, true);
  await environment.run(task(config));
  assert.deepEqual(environment.statuses, ['FAILED']);
  assert.equal(environment.deploymentsStarted, 0);
  assert.equal(environment.targetResults[0].exitCode, 127);
  assert.match(environment.targetResults[0].error!, /执行构建命令失败.*构建工具.*退出码 127/);
  assert.ok(environment.logs.some((line) => line.includes('go: not found')));
});

test('Engine preflight reports a missing daemon before deployment starts', async () => {
  const config = snapshot();
  config.definition.artifactType = 'DOCKER_IMAGE';
  const unavailable = [
    { command:'API info',message:/Docker Engine 连接失败/ },
  ];
  for (const tool of unavailable) {
    const environment = fixture(
      async (command) => (command.startsWith(tool.command) ? 1 : undefined),
      true,
    );
    await environment.run(task(config));
    assert.deepEqual(environment.statuses, ['FAILED']);
    assert.equal(environment.deploymentsStarted, 0);
    assert.match(environment.targetResults[0].error!, tool.message);
    assert.ok(!environment.commands.some((command) => command.includes('checkout --detach')));
  }
});

test('pre-activation failure releases ownership and leaves the previous release active', async () => {
  const release = snapshot();
  release.definition.stopCommand = 'echo fixture-stop-service';
  const environment = fixture(async (command) => {
    if (command.includes('sha256sum -c')) throw new BuildCommandError(1, 'bad checksum');
  });
  await environment.run(task(release));
  assert.deepEqual(environment.deployments, [{ status: 'FAILED', health: 'NOT_CHECKED' }]);
  assert.equal(
    environment.commands.some((command) => command.includes('mv -Tf')),
    false,
  );
  assert.ok(environment.commands.every((command) => !command.includes('fixture-stop-service')));
  assert.equal(environment.commands.filter((command) => command.includes('rmdir --')).length, 2);
});

test('file activation validates the candidate archive before stopping the current snapshot', async () => {
  const release = snapshot();
  release.definition.stopCommand = 'fixture-stop-candidate';
  const active = {
    ...release,
    releaseKey: randomUUID(),
    definition: { ...release.definition, stopCommand: 'fixture-stop-current' },
  };
  const environment = fixture(async () => undefined, false, undefined, active);
  await environment.run(task(release));
  const prepared = environment.commands.findIndex((command) => command.includes('sha256sum -c'));
  const activation = environment.commands.find((command) => command.includes('mv -Tf'))!;
  assert.ok(prepared >= 0 && environment.commands.indexOf(activation) > prepared);
  assert.ok(activation.indexOf('fixture-stop-current') < activation.indexOf('mv -Tf'));
  assert.match(activation, /fixture-stop-current/);
  assert.doesNotMatch(activation, /fixture-stop-candidate/);
  assert.deepEqual(environment.statuses, ['SUCCESS']);
});

test('only-build skips the publication lock, activation and deployment record', async () => {
  const environment = fixture(async () => undefined);
  await environment.run(task({ ...snapshot(), mode: 'BUILD_ONLY' }));
  assert.equal(
    environment.commands.some((command) => command.includes('.veyops-deployment-locks')),
    false,
  );
  assert.equal(
    environment.commands.some((command) => command.includes('mv -Tf')),
    false,
  );
  assert.equal(environment.deploymentsStarted, 0);
  assert.deepEqual(environment.statuses, ['SUCCESS']);
});

test('the Worker rejects stale webhook tasks using targets or secrets before opening SSH', async () => {
  const environment = fixture(async () => undefined);
  const automatic = { ...snapshot(), mode: 'BUILD_ONLY' as const, triggerType: 'WEBHOOK' as const };
  await assert.rejects(() => environment.run(task(automatic)), /隔离管理端/);
  await assert.rejects(
    () =>
      environment.run(
        task({
          ...automatic,
          definition: { ...automatic.definition, buildLocation: 'MANAGER' },
          secretVariables: { TOKEN: randomUUID() },
        }),
      ),
    /敏感环境变量/,
  );
  assert.deepEqual(environment.commands, []);
  assert.equal(environment.deploymentsStarted, 0);
});
