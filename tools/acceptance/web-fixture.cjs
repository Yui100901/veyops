// Render the actual Web components in memory. Never connect fixture pages to an API.
const { build } = require('esbuild');
const { resolve } = require('node:path');
const { chromium } = require(process.env.PLAYWRIGHT_MODULE || 'playwright-core');

async function browserFixture(jsx, check) {
  const result = await build({
    stdin: { contents: jsx, resolveDir: resolve(__dirname, '../../apps/web/src'), loader: 'tsx' },
    bundle: true,
    preserveSymlinks: true,
    define: { 'process.env.NODE_ENV': '"production"' },
    jsx: 'automatic',
    write: false,
    outdir: 'dist',
  });
  const browser = await chromium.launch({ executablePath: process.env.BROWSER_EXECUTABLE_PATH });
  try {
    const errors = [];
    async function isolatedPage() {
      const page = await browser.newPage();
      page.on('pageerror', (error) => errors.push(error));
      page.setDefaultTimeout(4000);
      await page.route('**/*', (route) => route.abort());
      await page.setContent(
        '<!doctype html><html lang="zh-CN"><body><div id="root"></div></body></html>',
      );
      for (const file of result.outputFiles.filter((file) => file.path.endsWith('.css')))
        await page.addStyleTag({ content: file.text });
      for (const file of result.outputFiles.filter((file) => file.path.endsWith('.js')))
        await page.addScriptTag({ content: file.text });
      return page;
    }
    await check(await isolatedPage(), isolatedPage);
    if (errors.length) throw errors[0];
  } finally {
    await browser.close();
  }
}

module.exports = { browserFixture };
