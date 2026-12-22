const assert = require('node:assert/strict');
const { randomUUID } = require('node:crypto');
const { mkdir, writeFile } = require('node:fs/promises');
const { resolve, join } = require('node:path');
const { fixture, eventually } = require('../fixture.cjs');

async function member(ctx, username, role = 'OPERATOR', projectIds = []) {
  const password = randomUUID();
  const user = await ctx.post('users', {
    username,
    password,
    role,
    restricted: projectIds.length > 0,
  });
  const temp = await ctx.login(username, password);
  const next = randomUUID();
  await temp.call(
    'POST',
    'auth/change-password',
    { currentPassword: password, newPassword: next },
    200,
  );
  if (projectIds.length) {
    const path = 'users/' + user.id + '/access';
    await ctx.call('PUT', path, { ...(await ctx.get(path)), projectIds });
  }
  return { user, ...(await ctx.login(username, next)) };
}

async function pageFor({ origin, cookie }, work) {
  const { chromium } = require(process.env.VEYOPS_PLAYWRIGHT_MODULE || 'playwright-core');
  const browser = await chromium.launch({
    executablePath: process.env.VEYOPS_CHROMIUM_EXECUTABLE || '/usr/bin/chromium',
    headless: true,
    args: ['--no-sandbox'],
  });
  try {
    const context = await browser.newContext({ baseURL: origin });
    const [name, value] = cookie.split('=');
    await context.addCookies([{ name, value, url: origin }]);
    const page = await context.newPage();
    page.setDefaultTimeout(12000);
    await work(page);
  } finally {
    await browser.close();
  }
}

async function record(proof) {
  console.log('PASS', proof.driver, proof.preset, proof.scenario, JSON.stringify(proof));
  if (!process.env.VEYOPS_SCENARIO_DIR) return;
  const dir = resolve(process.env.VEYOPS_SCENARIO_DIR);
  await mkdir(dir, { recursive: true, mode: 0o700 });
  const file = [proof.driver, proof.preset, proof.scenario].join('-') + '.json';
  await writeFile(join(dir, file), JSON.stringify(proof, null, 2) + '\n', {
    mode: 0o600,
    flag: 'wx',
  });
}

async function scenario(name, preset, run) {
  const drivers = process.argv.slice(2).filter((arg) => !arg.startsWith('--'));
  for (const driver of drivers.length ? drivers : ['sqlite', 'postgres']) {
    assert.ok(['sqlite', 'postgres'].includes(driver));
    const selections = process.argv.includes('--full')
      ? ['full']
      : process.argv.includes('--reduced')
        ? [preset]
        : [...new Set([preset, 'full'])];
    for (const selection of selections) {
      const proof = { driver, scenario: name, preset: selection };
      await fixture(driver, async (base) => {
        const settings = { VEYOPS_MODULES: '', VEYOPS_MODULE_FILE: '', VEYOPS_PRESET: selection };
        const host = async (extra, check, crash = false, capture) => {
          await base.serve(
            { ...settings, ...extra },
            async (ctx) => {
              const catalog = await ctx.get('modules');
              const installed = [...catalog.enabled].sort();
              if (!proof.modules) proof.modules = installed;
              else assert.deepEqual(installed, proof.modules, 'modules after clean restart');
              if (selection === 'full')
                assert.ok(
                  ['delivery', 'projects', 'monitor', 'wss', 'mqtt', 'actions'].every((id) =>
                    installed.includes(id),
                  ),
                );
              await check(ctx, catalog);
            },
            undefined,
            capture,
            { crashAfterVerify: crash },
          );
        };
        await run({ ...base, host, settings, proof, driver, preset: selection });
      });
      assert.ok(proof.modules?.length && proof.roles?.length);
      await record(proof);
    }
  }
}

const taskFinished = (ctx, id) =>
  eventually(async () => {
    const t = await ctx.get('tasks/' + id);
    return t.finishedAt && t;
  }, 150000);

module.exports = { member, pageFor, scenario, record, taskFinished, eventually };
