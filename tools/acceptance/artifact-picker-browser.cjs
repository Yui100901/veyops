// Invoked by the SQLite integration fixture when VEYOPS_ARTIFACT_BROWSER is enabled.
const assert = require('node:assert/strict');
const { chromium } = require(process.env.VEYOPS_PLAYWRIGHT_MODULE || 'playwright-core');

async function main() {
  const {
    origin,
    password,
    projectId,
    version,
    field,
    instanceId,
    runId,
    mode,
    selectedIds,
    completeRun,
  } = JSON.parse(process.env.VEYOPS_PICKER_FIXTURE);
  const browser = await chromium.launch({
    headless: true,
    channel: process.env.VEYOPS_CHROMIUM_CHANNEL || 'chrome',
  });
  let page;
  try {
    const ctx = await browser.newContext({ baseURL: origin });
    assert(
      (await ctx.request.post('/api/v1/auth/login', { data: { username: 'root', password } })).ok(),
    );
    page = await ctx.newPage();
    page.setDefaultTimeout(12000);
    await page.goto(
      '/#/projects/' +
        projectId +
        '/execution-graph?' +
        new URLSearchParams({ start: 'start', version, field }),
    );
    const form = page.locator('form.graph-run-form');
    const select = form.getByRole('combobox', { name: '产物版本', exact: true });
    await select.first().waitFor();
    if (mode === 'version') {
      for (let i = 0; i < 6; i++) {
        const response = page.waitForResponse(
          (r) => r.url().includes('/artifacts/choices?') && r.url().includes('cursor='),
        );
        await form.getByRole('button', { name: '下一页', exact: true }).click();
        assert((await response).ok());
      }
      await select.selectOption(instanceId);
      await page.reload();
    } else {
      await form.getByText('按构建记录填入', { exact: true }).click();
      await form.getByLabel('来源构建').selectOption(runId);
      await form.getByRole('button', { name: '填入产物版本', exact: true }).click();
    }
    if (mode === 'partial') {
      await form.getByText('browser-backend缺少可用版本，请补选').waitFor();
      await select.nth(2).selectOption(selectedIds[2]);
    }
    await page.waitForFunction(
      (ids) =>
        JSON.stringify(
          [...document.querySelectorAll('select[aria-label="产物版本"]')].map((s) => s.value),
        ) === JSON.stringify(ids),
      selectedIds ?? [instanceId],
    );
    await form.getByText('所选实例 · 可用', { exact: true }).first().waitFor();
    await form.getByRole('button', { name: '预览运行', exact: true }).click();
    await form
      .getByRole('link', { name: '来源运行 ' + runId.slice(0, 8) })
      .first()
      .waitFor();
    if (mode === 'partial')
      assert.equal(
        await form.getByRole('link', { name: '来源运行 ' + completeRun.slice(0, 8) }).count(),
        1,
      );
  } catch (err) {
    const view = await page
      ?.locator('main')
      .innerText({ timeout: 1000 })
      .catch(() => '');
    throw new Error(mode + ' · ' + err.message + '\n' + (view ?? '').slice(-2400), { cause: err });
  } finally {
    await browser.close();
  }
}
main().catch((err) => {
  console.error(err);
  process.exitCode = 1;
});
