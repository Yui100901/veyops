const assert = require('node:assert/strict');
const { execFile } = require('node:child_process');
const { randomUUID } = require('node:crypto');
const { once } = require('node:events');
const { createServer } = require('node:http');
const { promisify } = require('node:util');
const { fixture } = require('./fixture.cjs');

// A paged local Gitea API and Git advertisement. No external remotes, keys or webhooks.
async function verify(driver) {
  const token = randomUUID();
  let pages = 0,
    probes = 0;
  const host = createServer((req, res) => {
    const url = new URL(req.url, 'http://localhost');
    if (url.pathname.endsWith('/info/refs')) {
      probes++;
      const pkt = (text) => (4 + Buffer.byteLength(text)).toString(16).padStart(4, '0') + text;
      const sha = 'a'.repeat(40);
      res.writeHead(200, { 'content-type': 'application/x-git-upload-pack-advertisement' });
      res.end(
        pkt('# service=git-upload-pack\n') +
          '0000' +
          pkt(sha + ' HEAD\0symref=HEAD:refs/heads/main\n') +
          pkt(sha + ' refs/heads/main\n') +
          pkt(sha + ' refs/tags/v1\n') +
          '0000',
      );
      return;
    }
    if (
      url.pathname !== '/sub/api/v1/user/repos' ||
      req.headers.authorization !== 'token ' + token
    ) {
      res.writeHead(403).end();
      return;
    }
    pages++;
    const page = Number(url.searchParams.get('page'));
    const rows = ['team/app', 'other/app'].map((path, i) => ({
      id: i + 1,
      name: 'app',
      full_name: path,
      description: 'fixture',
      html_url: instance + '/' + path,
      clone_url: instance + '/' + path + '.git',
      private: i === 1,
      default_branch: i === 1 ? 'main' : null,
      archived: false,
    }));
    res
      .writeHead(200, { 'content-type': 'application/json' })
      .end(JSON.stringify(rows.slice(page - 1, page)));
  });
  host.listen(0, '127.0.0.1');
  await once(host, 'listening');
  const instance = 'http://127.0.0.1:' + host.address().port + '/sub';
  try {
    await fixture(driver, async ({ serve, env }) =>
      serve({}, async ({ get, post, call, login, origin }) => {
        async function user(username, role) {
          const currentPassword = randomUUID(),
            newPassword = randomUUID();
          await post('users', { username, password: currentPassword, role });
          const u = await login(username, currentPassword);
          await u.call('POST', 'auth/change-password', { currentPassword, newPassword }, 200);
          return login(username, newPassword);
        }
        const operator = await user('operator', 'OPERATOR');
        const viewer = await user('viewer', 'VIEWER');
        const credential = async (name) =>
          (await post('credentials', { name, type: 'GIT_TOKEN', secret: { token } })).id;
        const settings = {
          provider: 'GITEA',
          instance,
          name: 'fixture git',
          account: '',
          credentialId: await credential('discovery'),
          sharePrivate: false,
          enabled: true,
        };
        await operator.call('POST', 'git-sources', settings, 403);
        const source = (await post('git-sources', settings)).id;
        const project = (
          await post('projects', { name: 'Browser project', slug: 'browser-project' })
        ).id;
        const path = 'projects/' + project + '/git-sources/' + source + '/repositories';
        await call('GET', path, undefined, 409);
        await post('git-sources/' + source + '/refresh');
        assert.equal(pages, 3);
        assert.equal(probes, 0);
        assert.equal((await get(path)).items.length, 2);
        assert.equal((await operator.get(path)).items.length, 1);
        await viewer.call('GET', path, undefined, 403);
        await operator.call('POST', path, { selections: [{ remoteId: '2' }] }, 409);
        await call('PATCH', 'git-sources/' + source, { ...settings, sharePrivate: true });
        const checkout = await credential('checkout');
        const out = await promisify(execFile)(
          process.execPath,
          ['tools/acceptance/git-sources-browser.cjs'],
          {
            env: {
              ...process.env,
              VEYOPS_GIT_SOURCE_FIXTURE: JSON.stringify({
                origin,
                password: env.ADMIN_PASSWORD,
                source,
                project,
                checkout,
              }),
            },
            timeout: 120000,
          },
        );
        assert.ok(probes > 0);
        assert.ok(!JSON.stringify(await get(path)).includes(token));
        console.log('PASS', driver, 'Go standalone', out.stdout.trim());
      }),
    );
  } finally {
    host.closeAllConnections();
    await new Promise((ok) => host.close(ok));
  }
}
(async () => {
  for (const driver of process.argv.length > 2 ? process.argv.slice(2) : ['sqlite', 'postgres'])
    await verify(driver);
})().catch((e) => {
  console.error(e);
  process.exitCode = 1;
});
