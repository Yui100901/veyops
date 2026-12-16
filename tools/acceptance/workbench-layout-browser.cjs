// Run with Playwright Core and locally installed Chromium, like graph-pan-browser.cjs.
const assert = require('node:assert/strict');
const { browserFixture } = require('./web-fixture.cjs');

const fixture = `
  import {createRoot} from 'react-dom/client';
  import {ErrorBanner, Field, Form, Section} from './components';
  import {CredentialSelectField} from './pages/infrastructure/CredentialCreateForm';
  import {ResourceNavigationProvider, ResourceCreateLink} from './ResourceCreateLink';
  import './styles.css';
  import './workbench-layout.css';
  import './pages/images/image-workspace.css';
  const long = 'long-name-'.repeat(24);
  createRoot(document.getElementById('root')).render(
    <ResourceNavigationProvider role="ADMIN">
      <main className="workbench-stack main-content">
        <div className="panel image-source-controls">
          <Field label="来源"><select><option>{long}</option></select></Field>
          <ResourceCreateLink href="#/servers?new=server">接入服务器</ResourceCreateLink>
          <ResourceCreateLink href="#/images/registries?new=registry">添加镜像仓库</ResourceCreateLink>
        </div>
        <div className="panel workbench-filterbar credentials-filterbar">
          <Field label="凭据名称"><input type="search"/></Field>
          <Field label="类型"><select disabled><option>全部类型</option></select></Field>
          <Field label="状态"><select><option>全部状态</option></select></Field>
          <button className="button small secondary">清除筛选</button>
        </div>
        <Section title="服务配置" subtitle={long} body="regular">
          <Form onSubmit={e => e.preventDefault()} onCancel={() => {}}>
            <div className="form-grid">
              <CredentialSelectField label="SSH 凭据" required hint={long} onCreated={()=>{}}>
                <option>{long}</option>
              </CredentialSelectField>
              <Field label="备注"><input readOnly value={long}/></Field>
            </div>
            <ErrorBanner error={long} retry={() => {}}/>
            <div className="row-actions">
              <button type="button" className="button compact">查看执行链</button>
              <button type="button" className="button small icon-button" aria-label="编辑">改</button>
              <button type="button" className="button delete-icon-button" aria-label="删除">删</button>
            </div>
          </Form>
        </Section>
      </main>
    </ResourceNavigationProvider>
  );
`;

async function check(page) {
  await page.locator('.credential-choice').waitFor();
  for (const width of [1920, 1440, 1280, 1024, 960, 680, 560, 390, 320]) {
    await page.setViewportSize({ width, height: 900 });
    const report = await page.evaluate(() => {
      const issues = [];
      const main = document.querySelector('main');
      for (const el of main.querySelectorAll('section,div,form,button,label,small,a')) {
        if (el.clientWidth && el.scrollWidth > el.clientWidth + 1)
          issues.push([el.className || el.tagName, el.scrollWidth - el.clientWidth]);
      }
      const box = (selector) => document.querySelector(selector).getBoundingClientRect();
      const close = (a, b) => Math.abs(a - b) <= 1;
      if (
        !close(
          box('.panel-header').left +
            parseFloat(getComputedStyle(document.querySelector('.panel-header')).paddingLeft),
          box('.form-body').left +
            parseFloat(getComputedStyle(document.querySelector('.form-body')).paddingLeft),
        )
      )
        issues.push('double form inset');
      if (
        !close(box('.form-grid select').top, box('.form-grid input').top) &&
        box('.form-grid input').top < box('.form-grid small').bottom
      )
        issues.push('helper text displaces adjacent control');
      for (const selector of [
        '.image-source-controls',
        '.credentials-filterbar',
        '.credential-choice-controls',
        '.row-actions',
      ]) {
        const rects = [
          ...document.querySelector(selector).querySelectorAll('input, select, button, a'),
        ].map((el) => el.getBoundingClientRect());
        for (const [index, rect] of rects.entries()) {
          if (!close(rect.height, selector === '.row-actions' ? 36 : 40))
            issues.push([selector, rect.height]);
          for (const other of rects.slice(index + 1)) {
            if (rect.bottom <= other.top || other.bottom <= rect.top) continue;
            if (!close(rect.top, other.top) || other.left - rect.right < 5)
              issues.push([selector, 'misaligned or crowded']);
          }
        }
      }
      return issues;
    });
    assert.deepEqual(
      report,
      [],
      'Unexpected layout at width ' + width + ': ' + JSON.stringify(report),
    );
  }
  await page.getByText('新建凭据').click();
  const dialog = page.getByRole('dialog');
  await dialog.waitFor();
  assert(await dialog.evaluate((el) => el.scrollWidth === el.clientWidth));
  await dialog.getByRole('button', { name: '取消' }).click();
}

browserFixture(fixture, check).then(() => console.log('Shared controls passed.'));
