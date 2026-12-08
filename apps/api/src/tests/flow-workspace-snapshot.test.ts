import 'reflect-metadata';
import assert from 'node:assert/strict';
import { randomBytes, randomUUID } from 'node:crypto';
import {
  copyFile,
  lstat,
  mkdir,
  mkdtemp,
  readFile,
  readlink,
  rm,
  symlink,
  writeFile,
} from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import test from 'node:test';
import type { SshOptions, SshService, SshTarget } from '../infrastructure/ssh/ssh.service';
import type { TaskExecutionContext } from '../modules/tasks/tasks.types';

test(
  'whole workspace snapshots are independent, complete, and preserve internal links on restore',
  {
    skip: process.platform !== 'linux',
  },
  async (t) => {
    const root = await mkdtemp(join(tmpdir(), 'veyops-flow-snapshot-'));
    t.after(() => rm(root, { recursive: true, force: true }));
    process.env.DATA_DIR = root;
    process.env.ENCRYPTION_KEY = randomBytes(32).toString('hex');
    const { ArtifactPhysicalService } =
      await import('../modules/artifacts/artifact-physical.service.js');
    const { artifactPathDigest } = await import('../modules/artifacts/artifact-physical-paths.js');
    const { FlowWorkspaceService } =
      await import('../modules/execution-graphs/flow-workspace.service.js');
    const { ProcessRunnerService } =
      await import('../infrastructure/build-runner/process-runner.service.js');
    const processes = new ProcessRunnerService();
    const home = join(root, 'ssh-home');
    await mkdir(home);
    const target: SshTarget = {
      id: randomUUID(),
      name: 'local fixture',
      host: 'example.test',
      port: 22,
      username: 'operator',
      credentialId: randomUUID(),
      hostKeyFingerprint: 'SHA256:fixture',
    };
    const ssh = {
      execute: async (_target: SshTarget, command: string, options: SshOptions) => {
        const result = await processes.run('env', ['HOME=' + home, 'bash', '-c', command], {
          timeout: options.timeout ?? 10,
          signal: options.signal,
          onData: options.onData,
        });
        if (command.includes('input-BUILD_FILE') && !options.captureStdout)
          return { ...result, stdout: undefined };
        return result;
      },
      upload: (_target: SshTarget, origin: string, destination: string) =>
        copyFile(origin, destination),
    } as unknown as SshService;
    const workspaces = new FlowWorkspaceService(ssh, null!, null!, processes);
    const artifacts = new ArtifactPhysicalService(ssh, null!, processes, null!, null!);
    const placement = {
      location: 'TARGET',
      root: '~/work',
      projectSlug: 'fixture',
      target,
    } as const;
    const workspace = await workspaces.open(randomUUID(), placement);
    await mkdir(join(workspace.path, '.git'));
    await writeFile(join(workspace.path, '.git', 'HEAD'), 'ref: refs/heads/build\n');
    await writeFile(join(workspace.path, '.env.local'), 'LOCAL_ONLY=output\n');
    await writeFile(join(workspace.path, 'configured.env'), 'CONFIGURED=output\n');
    await mkdir(join(workspace.path, 'bin'));
    await writeFile(join(workspace.path, 'bin', 'build'), 'v1');
    await symlink('bin/build', join(workspace.path, 'command'));
    const input = {
      workspace,
      kind: 'DIRECTORY' as const,
      relativePath: '.',
      excludePaths: ['configured.env'],
      instanceId: randomUUID(),
    };
    const snapshot = await artifacts.collectFlowPath(input);
    assert.equal(snapshot.snapshotRunId, workspace.runId);
    assert.equal(snapshot.snapshotMode, 'FULL');
    assert.equal(snapshot.workspace, undefined);
    assert.equal(snapshot.path, join(home, '.veyops', 'artifacts', input.instanceId, 'payload'));
    assert.equal(
      await readFile(join(snapshot.path, '.git', 'HEAD'), 'utf8'),
      'ref: refs/heads/build\n',
    );
    assert.equal(await readFile(join(snapshot.path, '.env.local'), 'utf8'), 'LOCAL_ONLY=output\n');
    assert.equal(
      await readFile(join(snapshot.path, 'configured.env'), 'utf8'),
      'CONFIGURED=output\n',
    );
    assert.equal(await readlink(join(snapshot.path, 'command')), 'bin/build');
    assert.deepEqual(
      await artifactPathDigest(snapshot.path, 'DIRECTORY', undefined, undefined, true),
      {
        sha256: snapshot.sha256,
        sizeBytes: snapshot.sizeBytes,
      },
    );

    const filtered = await artifacts.collectFlowPath({
      ...input,
      instanceId: randomUUID(),
      fullWorkspace: false,
    });
    for (const item of ['.git', '.env.local', 'configured.env', 'command']) {
      await assert.rejects(lstat(join(filtered.path!, item)), { code: 'ENOENT' });
    }
    const subdirectory = await artifacts.collectFlowPath({
      ...input,
      relativePath: './bin',
      instanceId: randomUUID(),
    });
    assert.equal((await artifacts.verify(subdirectory, target)).status, 'AVAILABLE');
    assert.equal(await readFile(join(subdirectory.path!, 'build'), 'utf8'), 'v1');
    const file = await artifacts.collectFlowPath({
      workspace,
      relativePath: './bin/build',
      kind: 'FILE',
      instanceId: randomUUID(),
    });
    assert.equal(file.fileName, 'build');
    assert.equal(await readFile(file.path!, 'utf8'), 'v1');

    await writeFile(join(workspace.path, 'bin', 'build'), 'v2');
    const next = await artifacts.collectFlowPath({ ...input, instanceId: randomUUID() });
    assert.notEqual(next.sha256, snapshot.sha256);
    const archive = join(home, 'snapshot.tar.gz');
    const receipt = await artifacts.stageServerArchive(snapshot, target, archive, undefined, '.');
    await workspaces.cleanup(workspace);
    assert.equal((await artifacts.verify(snapshot, target)).status, 'AVAILABLE');
    assert.equal(await readFile(join(snapshot.path, 'bin', 'build'), 'utf8'), 'v1');

    const restored = await workspaces.open(randomUUID(), placement);
    const context: TaskExecutionContext = {
      signal: new AbortController().signal,
      log: () => undefined,
      startTarget: async () => randomUUID(),
      finishTarget: async () => undefined,
      startStep: async () => randomUUID(),
      finishStep: async () => undefined,
    };
    const stageSnapshot = async (destination: string) => {
      await copyFile(archive, destination);
      return {
        ...receipt,
        treeChecksum: snapshot.sha256!,
        treeSize: snapshot.sizeBytes!,
        treeAllowsLinks: true,
      };
    };
    await workspaces.restore(restored, snapshot.sha256!, context, stageSnapshot);
    assert.equal(await readlink(join(restored.path, 'command')), 'bin/build');
    assert.equal(await readFile(join(restored.path, 'command'), 'utf8'), 'v1');
    const sibling = await workspaces.open(randomUUID(), placement);
    await workspaces.restore(
      sibling,
      snapshot.sha256!,
      context,
      async () => {
        throw new Error('A server snapshot should be staged on the target');
      },
      async (path, destination) => {
        const transferred = await artifacts.stageRemotePathArchive(
          snapshot,
          destination,
          path,
          '.',
          context.signal,
        );
        assert.equal(transferred.mode, 'LOCAL');
        return {
          ...transferred,
          treeChecksum: snapshot.sha256!,
          treeSize: snapshot.sizeBytes!,
          treeAllowsLinks: true,
        };
      },
    );
    assert.notEqual(sibling.path, restored.path);
    await writeFile(join(sibling.path, 'bin', 'build'), 'rebuilt');
    assert.equal(await readFile(join(restored.path, 'command'), 'utf8'), 'v1');
    assert.equal(await readFile(join(snapshot.path, 'bin', 'build'), 'utf8'), 'v1');
    await workspaces.cleanup(sibling);
    await t.test(
      'stages named artifacts outside the active checkout and reuses the pinned receipt',
      async () => {
        const binding = {
          key: 'BUILD_FILE',
          fingerprint: file.sha256!,
          fileName: file.fileName,
          sha256: file.sha256,
          sizeBytes: file.sizeBytes,
        };
        const stageFile = (destination: string) =>
          artifacts.stageRemotePathArchive(file, target, destination, '.', context.signal);
        await assert.rejects(
          workspaces.stageArtifactInput(
            restored,
            target,
            binding,
            context,
            async (destination) => ({
              ...(await stageFile(destination)),
              checksum: '0'.repeat(64),
            }),
          ),
        );
        const materialized = await workspaces.stageArtifactInput(
          restored,
          target,
          binding,
          context,
          stageFile,
        );
        assert.equal(await readFile(materialized, 'utf8'), 'v1');
        assert.ok(!materialized.startsWith(restored.path + '/'));
        assert.equal(
          await workspaces.stageArtifactInput(restored, target, binding, context, async () => {
            throw new Error('a confirmed transfer should not be repeated');
          }),
          materialized,
        );
        await assert.rejects(
          workspaces.stageArtifactInput(
            restored,
            target,
            { ...binding, fingerprint: '1'.repeat(64) },
            context,
            stageFile,
          ),
        );
        await writeFile(materialized, 'v2');
        await assert.rejects(
          workspaces.stageArtifactInput(restored, target, binding, context, stageFile),
        );
        await rm(materialized);
        await assert.rejects(
          workspaces.stageArtifactInput(restored, target, binding, context, stageFile),
        );
      },
    );
    await symlink(home, join(restored.path, 'external'));
    const rejectedInstanceId = randomUUID();
    await assert.rejects(
      artifacts.collectFlowPath({
        workspace: restored,
        kind: 'DIRECTORY',
        relativePath: '.',
        instanceId: rejectedInstanceId,
      }),
      /外部链接/,
    );
    await assert.rejects(
      lstat(join(home, '.veyops', 'artifacts', '.staging-' + rejectedInstanceId)),
      { code: 'ENOENT' },
    );
    assert.equal((await artifacts.remove(snapshot, target)).status, 'DELETED');
    assert.equal((await artifacts.verify(next, target)).status, 'AVAILABLE');
  },
);
