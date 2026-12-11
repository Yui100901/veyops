const assert = require('node:assert/strict');
const { randomUUID } = require('node:crypto');

async function verifyWorkspaceCommand(binary, target, privateKey, root) {
  require('reflect-metadata');
  const { SshService } = require('../../apps/api/dist/infrastructure/ssh/ssh.service');
  const {
    FlowWorkspaceService,
  } = require('../../apps/api/dist/modules/execution-graphs/flow-workspace.service');
  const before = process.env.VEYOPS_WORKSPACE_COMMAND_GO_BINARY;
  process.env.VEYOPS_WORKSPACE_COMMAND_GO_BINARY = binary;
  const ssh = new SshService({ decrypt: async () => ({ privateKey }) });
  const service = new FlowWorkspaceService(ssh, null, null, null);
  const runId = randomUUID();
  const context = {
    signal: AbortSignal.timeout(30000),
    log(text, host) {
      assert.equal(host, target.id);
      logs.push(text);
    },
  };
  const logs = [];
  try {
    const workspace = await service.open(
      runId,
      { location: 'TARGET', projectSlug: 'command-fixture', target, root },
      context.signal,
    );
    const run = (command, directory = '.') =>
      service.command(
        workspace,
        {
          taskId: randomUUID(),
          command,
          directory,
          timeout: 8,
          variables: {
            values: { CHANNEL: 'acceptance', TOKEN: 'fixture-private-value' },
            secrets: ['fixture-private-value'],
          },
        },
        context,
      );
    await run('mkdir src');
    const result = await run(
      'test "$CHANNEL" = acceptance && test "$PWD" = "$VEYOPS_WORKSPACE/src"; printf "%s" "$TOKEN" >&2; printf "done\\n"',
      'src',
    );
    assert.equal(result.exitCode, 0);
    assert.match(logs.join(''), /done/);
    assert.match(logs.join(''), /\[REDACTED\]/);
    assert.ok(!logs.join('').includes('fixture-private-value'));
    await assert.rejects(run('exit 23'), /23/);
    await assert.rejects(run('touch must-not-run', '../'), /./);
    await service.cleanup(workspace, context.signal);
  } finally {
    ssh.onApplicationShutdown();
    if (before === undefined) delete process.env.VEYOPS_WORKSPACE_COMMAND_GO_BINARY;
    else process.env.VEYOPS_WORKSPACE_COMMAND_GO_BINARY = before;
  }
}
module.exports = { verifyWorkspaceCommand };
