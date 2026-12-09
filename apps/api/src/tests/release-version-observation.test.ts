import assert from 'node:assert/strict';
import { execFile } from 'node:child_process';
import { randomUUID } from 'node:crypto';
import { existsSync } from 'node:fs';
import { mkdtemp, mkdir, rename, rm, symlink, unlink, writeFile } from 'node:fs/promises';
import { basename, join } from 'node:path';
import { tmpdir } from 'node:os';
import { test } from 'node:test';
import { promisify } from 'node:util';
import type { SshService, SshTarget } from '../infrastructure/ssh/ssh.service';
import {
  captureComposeServices,
  parseComposeRuntime,
  readComposeRuntime,
} from '../modules/deployments/compose-version-evidence';
import { graphComposeProject } from '../modules/deployments/deployment-scope';
import {
  expectedReleaseVersion,
  observeReleaseVersion,
  type ReleaseVersionInput,
} from '../modules/deployments/release-version-observation';

const exec = promisify(execFile);
const gitBash = join(process.env.ProgramFiles ?? 'C:\\Program Files', 'Git', 'bin', 'bash.exe');
const shell = process.platform === 'win32' && existsSync(gitBash) ? gitBash : 'sh';
const target: SshTarget = {
  id: randomUUID(),
  host: 'fixture',
  name: 'fixture',
  port: 22,
  username: 'ops',
  credentialId: 'fixture',
  hostKeyFingerprint: 'fixture',
};
const digest = (n: string) => 'sha256:' + n.repeat(64);
const base = { projectId: randomUUID(), serviceId: randomUUID(), environmentId: randomUUID() };
const fileVersion = randomUUID();
const paths = (path: string) => ({
  ...base,
  deployPath: path,
  composeJson: null,
  snapshotJson: JSON.stringify({
    ...base,
    releaseKey: fileVersion,
    definition: { artifactType: 'FILE', deployPath: path },
  }),
});
function localSsh(cwd: string, env: Record<string, string> = {}): Pick<SshService, 'execute'> {
  return {
    execute: async (_t, script, options) => {
      try {
        const { stdout } = await exec(shell, ['-c', 'export PATH="$PWD:$PATH"\n' + script], {
          cwd,
          env: { ...process.env, ...env },
          timeout: 5000,
        });
        options.onData?.(stdout, 'stdout');
        return { exitCode: 0, stdout };
      } catch (error) {
        return { exitCode: Number((error as NodeJS.ErrnoException).code) || 1 };
      }
    },
  };
}

test('observes the current managed file release and rejects missing, symlinked or unowned evidence', async () => {
  // Node and the target shell must see the same directory under the allowed deployment root.
  const nativeTmp =
    process.platform === 'win32'
      ? (await exec(shell, ['-c', 'cygpath -aw /tmp'])).stdout.trim()
      : '/tmp';
  const root = await mkdtemp(join(nativeTmp, 'veyops-check-version-'));
  try {
    const other = randomUUID(),
      marker = join(root, '.veyops-managed'),
      link = join(root, 'current');
    for (const version of [fileVersion, other])
      await mkdir(join(root, 'releases', version), { recursive: true });
    await writeFile(marker, Object.values(base).join(':'));
    await symlink('releases/' + fileVersion, link, 'dir');
    const input = paths('/tmp/' + basename(root));
    const observe = () => observeReleaseVersion(localSsh(root), target, input);
    assert.equal((await observe()).status, 'MATCH');
    await unlink(link);
    await symlink('releases/' + other, link, 'dir');
    const drift = await observe();
    assert.equal(drift.status, 'DRIFT');
    assert.equal(drift.actual, 'releases/' + other);
    await unlink(link);
    await symlink('releases/' + randomUUID(), link, 'dir');
    assert.equal((await observe()).status, 'UNKNOWN');
    await unlink(link);
    await symlink('releases/' + other, link, 'dir');
    await unlink(marker);
    assert.equal((await observe()).status, 'UNKNOWN');
    await writeFile(join(root, 'injected-marker'), Object.values(base).join(':'));
    await symlink('injected-marker', marker, 'file');
    assert.equal((await observe()).status, 'UNKNOWN');
    await unlink(marker);
    await writeFile(marker, Object.values(base).join(':'));
    await rename(join(root, 'releases'), join(root, 'alternate'));
    await symlink('alternate', join(root, 'releases'), 'dir');
    assert.equal((await observe()).status, 'UNKNOWN');
    assert.equal(expectedReleaseVersion({ ...input, serviceId: randomUUID() }), null);
    assert.equal(expectedReleaseVersion({ ...input, snapshotJson: null }), null);
  } finally {
    await rm(root, { recursive: true, force: true });
  }
});

const deployPath = '/srv/version-app';
const definition = { artifactType: 'DOCKER_IMAGE' as const, deployPath };
const project = graphComposeProject({ ...base, definition });
const composeSnapshot = JSON.stringify({
  ...base,
  definition,
  graphDeployment: { method: 'COMPOSE', composeProject: project },
});
const pin = { imageReference: 'example:latest', imageId: digest('a') };
const imageInput = (extra = {}): ReleaseVersionInput => ({
  ...base,
  deployPath,
  snapshotJson: composeSnapshot,
  composeJson: JSON.stringify({
    ...pin,
    composeProject: project,
    dockerEngineId: 'engine-a',
    ...extra,
  }),
});
const runtimeImages = [{ service: 'app', imageId: pin.imageId, platform: 'linux/amd64' }];
const replica = (i: number, imageId: string, service = 'app', reference = 'example:latest') =>
  '/' + service + '-' + i + '|' + service + '|' + imageId + '|' + reference + '|False|true';
const runtime = (rows: string[], platforms: Record<string, string>) =>
  [
    'VEYOPS_MEMBERS_BEGIN',
    ...rows,
    'VEYOPS_MEMBERS_END',
    ...Object.entries(platforms).map(([k, v]) => 'VEYOPS_PLATFORM=' + k + '|' + v),
    'VEYOPS_MEMBERS_STABLE',
  ].join('\n') + '\n';
function staticSsh(stdout: string, exitCode = 0, requests: string[] = []) {
  const snapshot = parseComposeRuntime(stdout);
  return {
    execute: async () => ({ stdout, exitCode }),
    withDocker: async (_target: unknown, _opts: unknown, run: (e: never) => Promise<unknown>) =>
      run({
        json: async (path: string) => {
          requests.push(path);
          if (path === '/info') return { ID: exitCode === 43 ? 'different' : 'engine-a' };
          if (!snapshot) throw Error('invalid sample');
          const ids = snapshot.replicas.map((_, i) => (i + 1).toString(16).padStart(64, '0'));
          if (path.startsWith('/containers/json')) return ids.map((Id) => ({ Id }));
          if (path.startsWith('/containers/')) {
            const Id = path.split('/')[2]!,
              r = snapshot.replicas[ids.indexOf(Id)]!;
            return {
              Id,
              Image: r.imageId,
              Name: '/' + r.name,
              Config: {
                Image: r.reference,
                Labels: {
                  'com.docker.compose.project': project,
                  'com.docker.compose.service': r.service,
                },
              },
              State: { Running: true },
            };
          }
          const id = decodeURIComponent(path.slice(8, -5));
          const platform = snapshot.platforms.get(id);
          const [Os, Architecture, Variant] = (platform ?? '').split('/');
          return { Id: id, Os, Architecture, Variant };
        },
      } as never),
  } as unknown as Pick<SshService, 'execute' | 'withDocker'>;
}

test('compares each running replica by service, immutable configuration ID and platform, including a retagged image', async () => {
  const next = digest('b'),
    other = digest('c');
  const platforms = {
    [pin.imageId]: 'linux/amd64',
    [next]: 'linux/amd64',
    [other]: 'linux/arm64/v8',
  };
  const rows = [replica(1, pin.imageId), replica(2, next)];
  const matched = await observeReleaseVersion(
    staticSsh(runtime([rows[0]!], platforms)),
    target,
    imageInput({ runtimeImages }),
  );
  assert.equal(matched.status, 'MATCH');
  const inconsistent = runtime([rows[0]!], { [pin.imageId]: 'linux/arm64/v8' });
  assert.equal(
    (await observeReleaseVersion(staticSsh(inconsistent), target, imageInput({ runtimeImages })))
      .status,
    'UNKNOWN',
  );
  const drift = await observeReleaseVersion(
    staticSsh(runtime(rows, platforms)),
    target,
    imageInput({ runtimeImages }),
  );
  assert.equal(drift.status, 'DRIFT');
  assert.deepEqual(
    drift.replicas?.map((r) => r.status),
    ['MATCH', 'DRIFT'],
  );
  assert.equal(drift.replicas?.[1]?.imageId, next);
  assert.equal(
    (
      await observeReleaseVersion(
        staticSsh(runtime([replica(1, other)], platforms)),
        target,
        imageInput({ runtimeImages }),
      )
    ).status,
    'UNKNOWN',
  );
  assert.equal(
    (await observeReleaseVersion(staticSsh(runtime([], {})), target, imageInput({ runtimeImages })))
      .status,
    'DRIFT',
  );
  const legacy = await observeReleaseVersion(
    staticSsh(runtime([replica(3, next)], platforms)),
    target,
    imageInput(),
  );
  assert.equal(legacy.status, 'DRIFT');
  assert.equal(
    (await observeReleaseVersion(staticSsh(runtime([replica(3, next)], {})), target, imageInput()))
      .status,
    'UNKNOWN',
  );
  const noEngine = await observeReleaseVersion(staticSsh('', 43), target, imageInput());
  assert.equal(noEngine.status, 'UNKNOWN');
  assert.equal(noEngine.actual, null);
  assert.deepEqual(captureComposeServices(runtime([rows[0]!], platforms), [pin]), runtimeImages);
  assert.equal(captureComposeServices(runtime(rows, platforms), [pin]), undefined);
});

test('a project-scoped Docker collection uses read-only operations and validates stable instance membership', async () => {
  const root = await mkdtemp(join(tmpdir(), 'veyops-docker-version-'));
  try {
    const id = 'c'.repeat(64);
    const script = [
      '#!/bin/sh',
      'set -eu',
      'case "$1 $2" in',
      '"info --format") echo engine-a ;;',
      '"ps --filter") test "$3" = "label=com.docker.compose.project=$PROJECT"; echo "$CONTAINER" ;;',
      '"container inspect") test "$6" = "$CONTAINER"; printf "%s\\n" "$ROW" ;;',
      '"image inspect") test "$6" = "$IMAGE"; case "$4" in *Variant*) exit 1 ;; esac; printf "VEYOPS_PLATFORM=%s|linux/amd64\\n" "$IMAGE" ;;',
      '*) exit 1 ;;',
      'esac',
    ].join('\n');
    await writeFile(join(root, 'docker'), script, { mode: 0o700 });
    const ssh = localSsh(root, {
      PROJECT: project,
      CONTAINER: id,
      IMAGE: pin.imageId,
      ROW: replica(2, pin.imageId),
    });
    const observation = await observeReleaseVersion(
      staticSsh(runtime([replica(2, pin.imageId)], { [pin.imageId]: 'linux/amd64' })),
      target,
      imageInput({ runtimeImages }),
    );
    assert.equal(observation.status, 'MATCH');
    assert.equal(observation.replicas?.[0]?.platform, 'linux/amd64');
    const collected = await ssh.execute(target, readComposeRuntime(project), { timeout: 5 });
    assert.deepEqual(captureComposeServices(collected.stdout!, [pin]), runtimeImages);
    const partial = collected.stdout!.replace('VEYOPS_MEMBERS_STABLE', 'incomplete');
    const unknown = await observeReleaseVersion(
      staticSsh(partial),
      target,
      imageInput({ runtimeImages }),
    );
    assert.equal(unknown.status, 'UNKNOWN');
    assert.equal(unknown.actual, null);
  } finally {
    await rm(root, { recursive: true, force: true });
  }
});

test('a manually bound standalone container uses its exact registered name and observed configuration ID', async () => {
  const input: ReleaseVersionInput = {
    ...paths('/srv/app'),
    snapshotJson: null,
    standalone: {
      name: 'checkout.api',
      imageId: pin.imageId,
      serverId: target.id,
      fingerprint: target.hostKeyFingerprint!,
      engine: 'engine-a',
      platform: 'linux/amd64',
    },
  };
  const invalidCompose = { ...input, composeJson: '{}' };
  assert.equal(expectedReleaseVersion(invalidCompose), null);
  const both = { ...imageInput({ runtimeImages }), standalone: input.standalone };
  assert.equal(
    (
      await observeReleaseVersion(
        staticSsh(
          runtime([replica(1, pin.imageId), replica(2, digest('b'))], {
            [digest('b')]: 'linux/amd64',
          }),
        ),
        target,
        both,
      )
    ).replicas?.length,
    2,
  );
  const moved = digest('f');
  const stdout = runtime(['/checkout.api|checkout.api|' + moved + '|example:latest|False|true'], {
    [moved]: 'linux/amd64',
  });
  const requests: string[] = [];
  const result = await observeReleaseVersion(staticSsh(stdout, 0, requests), target, input);
  assert.equal(result.status, 'DRIFT');
  assert.equal(result.replicas?.[0]?.imageId, moved);
  const list = requests.find((p) => p.startsWith('/containers/json'))!;
  assert.deepEqual(JSON.parse(new URL('http://fixture' + list).searchParams.get('filters')!), {
    status: ['running'],
    name: ['^/checkout\\.api$'],
  });
  const foreign = await observeReleaseVersion(
    staticSsh(stdout.replace('/checkout.api', '/other')),
    target,
    input,
  );
  assert.equal(foreign.status, 'UNKNOWN');
  const replaced = await observeReleaseVersion(
    staticSsh(stdout),
    { ...target, hostKeyFingerprint: 'other' },
    input,
  );
  assert.equal(replaced.status, 'UNKNOWN');
  assert.equal(replaced.actual, null);
});
