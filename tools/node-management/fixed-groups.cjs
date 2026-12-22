// Exercise the actual target menu with a controlled transport. The Go
// route is covered by TestNodeFixedSelection and TestNodeLegacyPaths.
const assert = require('node:assert/strict');
const { build } = require('esbuild');
const { chromium } = require(process.env.VEYOPS_PLAYWRIGHT_MODULE || 'playwright-core');

async function run() {
  const bundle = await build({
    stdin: {
      contents: `
        import React from 'react';
        import { createRoot } from 'react-dom/client';
        import { GroupedTargetPicker } from './apps/web/src/pages/operations/CompactTargetPicker';
        const servers = Array.from({length: 7}, (_, i) => ({ id: 's'+i, name: 'Web-0'+i, host: 'fixture-'+i, tags: [] }));
        const groups = [{ id:'g', name:'Web 集群', serverIds:['s1','s0'], memberRevision:7 },
          { id:'h', name:'机柜', serverIds:['s2','s0'], memberRevision:1 },
          { id:'partial', name:'不完整', serverIds:['s1','missing'], memberRevision:2 }];
        function Fixture() {
          const [selection,setSelection] = React.useState({serverIds:[],groupIds:[]});
          return <><GroupedTargetPicker servers={servers} groups={groups} selection={selection}
            fixedServers={location.pathname==='/fixed'} onChange={setSelection} showCreateActions={false} />
            <output>{JSON.stringify(selection)}</output></>;
        }
        createRoot(document.getElementById('root')).render(<Fixture/>);
      `,
      resolveDir: process.cwd(),
      loader: 'tsx',
    },
    bundle: true,
    write: false,
    outdir: 'memory',
    jsx: 'automatic',
    define: { 'process.env.NODE_ENV': '"production"' },
  });
  const browser = await chromium.launch({
    executablePath: process.env.VEYOPS_CHROMIUM_EXECUTABLE || '/usr/bin/chromium',
    headless: true,
  });
  try {
    for (const width of [1280, 390]) {
      const page = await browser.newPage({ viewport: { width, height: 760 } });
      page.setDefaultTimeout(5000);
      const errors = [];
      page.on('pageerror', (error) => errors.push(error.message));
      let stale = true;
      const calls = [];
      await page.route('http://picker.test/**', async (route) => {
        const req = route.request();
        const path = new URL(req.url()).pathname;
        if (path.startsWith('/api/')) {
          calls.push([path, req.postDataJSON()]);
          return route.fulfill(
            stale
              ? { status: 409, json: { error: { message: '分组成员已更新' } } }
              : {
                  json: { data: { id: 'g', serverIds: ['s1', 's0'], memberRevision: 7 } },
                },
          );
        }
        return route.fulfill({
          contentType: 'text/html',
          body: '<meta charset="utf-8"><div id="root"></div>',
        });
      });
      async function mount(path) {
        await page.goto('http://picker.test/' + path);
        for (const file of bundle.outputFiles) {
          if (file.path.endsWith('.css')) await page.addStyleTag({ content: file.text });
          else await page.addScriptTag({ content: file.text });
        }
        await page.getByRole('button').press('Enter');
      }
      const chosen = async () => JSON.parse(await page.locator('output').innerText());
      const group = (name) => page.getByRole('menuitemcheckbox', { name: new RegExp(name) });
      await mount('fixed');
      assert.equal(await group('不完整').getAttribute('aria-disabled'), 'true');
      await page.getByRole('menuitem', { name: '收起分组 Web 集群' }).click();
      await page.getByRole('searchbox').fill('Web-01');
      await group('Web 集群').click();
      assert.deepEqual(
        (await page.locator('.server-target-review li').allTextContents()).map(
          (x) => x.split(' · ')[0],
        ),
        ['Web-01', 'Web-00'],
      );
      assert.deepEqual((await chosen()).serverIds, []);
      await page.getByText('确认固定完整名单').click();
      await page.getByRole('alert').waitFor();
      assert.deepEqual((await chosen()).serverIds, []);
      stale = false;
      await page.getByText('确认固定完整名单').press('Enter');
      await page.locator('.server-target-review').waitFor({ state: 'hidden' });
      assert.deepEqual(await chosen(), { serverIds: ['s1', 's0'], groupIds: [] });
      assert.deepEqual(
        calls,
        Array(2).fill(['/api/v1/server-groups/g/resolve', { expectedMemberRevision: 7 }]),
      );
      await mount('dynamic');
      await group('Web 集群').click();
      await group('机柜').click();
      assert.deepEqual(await chosen(), { serverIds: [], groupIds: ['g', 'h'] });
      assert.equal(calls.length, 2);
      assert.deepEqual(errors, []);
      await page.close();
      console.log('PASS fixed and dynamic groups', width);
    }
  } finally {
    await browser.close();
  }
}
run().catch((error) => {
  console.error(error);
  process.exitCode = 1;
});
