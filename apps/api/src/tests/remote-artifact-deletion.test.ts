import 'reflect-metadata';
import assert from 'node:assert/strict';
import { randomBytes, randomUUID } from 'node:crypto';
import { readFile } from 'node:fs/promises';
import test from 'node:test';
import { SshService, type SshTarget } from '../infrastructure/ssh/ssh.service';
import { ArtifactPhysicalService } from '../modules/artifacts/artifact-physical.service';
import { shellQuote } from '../modules/pipelines/pipeline.validation';
import type { CredentialsService } from '../modules/credentials/credentials.service';
import type { ServersService } from '../modules/servers/servers.service';

test(
  'SSH verifies deleted file, directory and Docker image before delivery',
  {
    skip: !process.env.VEYOPS_ARTIFACT_TEST_HOST,
    timeout: 120000,
  },
  async () => {
    const id = randomUUID();
    const password = process.env.VEYOPS_ARTIFACT_TEST_PASSWORD;
    const keyFile = process.env.VEYOPS_ARTIFACT_TEST_KEY;
    const hostKeyFingerprint = process.env.VEYOPS_ARTIFACT_TEST_FINGERPRINT;
    assert.ok((keyFile || password) && hostKeyFingerprint);
    process.env.ENCRYPTION_KEY = randomBytes(32).toString('hex');
    const target: SshTarget = {
      id,
      name: 'artifact-test',
      host: process.env.VEYOPS_ARTIFACT_TEST_HOST!,
      port: Number(process.env.VEYOPS_ARTIFACT_TEST_PORT || 22),
      username: process.env.VEYOPS_ARTIFACT_TEST_USER || 'root',
      credentialId: 'test',
      hostKeyFingerprint,
    };
    const secret = keyFile ? { privateKey: await readFile(keyFile, 'utf8') } : { password };
    const credentials = { decrypt: async () => secret } as unknown as CredentialsService;
    const transport = new SshService(credentials);
    const home = '/tmp/veyops-verify-' + id;
    const image = 'veyops-artifact-check:' + id;
    const label = 'veyops.verify=' + id;
    const workspace = home + '/source';
    const run = async (command: string) => {
      const result = await transport.execute(target, 'set -eu\n' + command, {
        timeout: 30,
        captureStdout: true,
      });
      assert.equal(result.exitCode, 0);
      return result.stdout?.trim();
    };
    // Give the artifact store a private home. The host's configured workspace and stores are untouched.
    const ssh = new SshService(credentials);
    ssh.execute = (server, command, options) =>
      transport.execute(server, 'export HOME=' + shellQuote(home) + '\n' + command, options);
    const servers = { get: async () => target } as unknown as ServersService;
    const artifacts = new ArtifactPhysicalService(ssh, servers, null!, credentials, null!);
    await run('umask 077; mkdir -- ' + home);
    try {
      await run(
        'mkdir -p ' +
          workspace +
          '/dir; printf %s ' +
          id +
          ' > ' +
          workspace +
          '/dir/data; cp ' +
          workspace +
          '/dir/data ' +
          workspace +
          '/file',
      );
      for (const [kind, relativePath] of [
        ['FILE', 'file'],
        ['DIRECTORY', 'dir'],
      ] as const) {
        const artifact = await artifacts.collectServerPath({
          target,
          workspace,
          kind,
          relativePath,
          instanceId: randomUUID(),
        });
        assert.ok(artifact.path?.startsWith(home + '/.veyops/artifacts/'));
        assert.equal((await artifacts.verify(artifact)).status, 'AVAILABLE');
        const path = shellQuote(artifact.path!);
        const archive = home + '/' + kind + '.tgz';
        await artifacts.stageRemotePathArchive(
          artifact,
          target,
          archive,
          '.',
          new AbortController().signal,
        );
        await run(
          'rm -- ' + archive + '; printf changed > ' + path + (kind === 'DIRECTORY' ? '/data' : ''),
        );
        assert.equal((await artifacts.verify(artifact)).status, 'CHANGED');
        await run('rm -r -- ' + path);
        assert.equal((await artifacts.verify(artifact)).status, 'MISSING');
        await assert.rejects(
          artifacts.stageRemotePathArchive(
            artifact,
            target,
            archive,
            '.',
            new AbortController().signal,
          ),
        );
      }
      await run(
        '! docker image inspect ' +
          image +
          ' >/dev/null 2>&1; tar -cf - -C ' +
          workspace +
          ' file | docker image import --change ' +
          shellQuote('LABEL ' + label) +
          ' - ' +
          image,
      );
      const registered = await artifacts.describeFlowImage(image, 'manager', target);
      assert.equal((await artifacts.verifyFlowImage(registered)).status, 'AVAILABLE');
      assert.equal((await artifacts.materializeFlowImage(registered, target)).mode, 'SAME_SERVER');
      await run('docker image rm ' + image);
      assert.equal((await artifacts.verifyFlowImage(registered)).status, 'MISSING');
      await assert.rejects(artifacts.materializeFlowImage(registered, target), /不存在/);
    } finally {
      await run(
        'if docker image inspect ' +
          image +
          ' >/dev/null 2>&1; then test "$(docker image inspect --format ' +
          shellQuote('{{index .Config.Labels "veyops.verify"}}') +
          ' ' +
          image +
          ')" = ' +
          id +
          '; docker image rm ' +
          image +
          '; fi\n' +
          'test "$(realpath -e -- ' +
          home +
          ')" = ' +
          home +
          '; rm -r -- ' +
          home,
      );
    }
  },
);
