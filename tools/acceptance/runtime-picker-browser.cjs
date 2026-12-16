// Run with PLAYWRIGHT_MODULE and BROWSER_EXECUTABLE_PATH set. No SSH or live API.
const assert = require('node:assert/strict');
const { browserFixture } = require('./web-fixture.cjs');

const fixture = `
  import { createRoot } from 'react-dom/client';
  import { MonitorEditor } from './pages/service-monitor/MonitorEditor';
  import './styles.css';
  const hosts = ['A', 'B', 'C'].map(id => ({id, name: id, host: id + '.test'}));
  const reply = data => Response.json({data});
  const unit = {type:'SYSTEMD', name:'foo.bar@blue.service', id:'foo.bar@blue.service', status:'STOPPED'};
  const container = {type:'DOCKER', name:'/shop-api-1', id:'c'.repeat(64), image:'example:v4',
    composeProject:'shopping', status:'RUNNING'};
  window.posts = [];
  window.fetch = async (url, options) => {
    const path = url.replace('/api/v1', '');
    if (options.method && options.method !== 'GET') {
      window.posts.push([path, JSON.parse(options.body)]);
      return reply({id: 'saved'});
    }
    if (path === '/servers') return reply(hosts);
    if (path === '/servers/A/runtime-services') {
      if (!window.resolveA) await new Promise(done => { window.resolveA = done; });
      return reply({items: [container], errors:[{type:'SYSTEMD', message:'不可用'}]});
    }
    if (path === '/servers/B/runtime-services')
      return reply({items: [unit], errors:[{type:'DOCKER', message:'不可用'}]});
    if (path === '/servers/C/runtime-services')
      return Response.json({error:{message:'denied'}},{status:403});
    return reply([]);
  };
  const root = createRoot(document.getElementById('root'));
  window.openEditor = (record, query = '') =>
    root.render(<MonitorEditor key={record?.id || query} record={record} query={new URLSearchParams(query)} />);
  openEditor();
`;

async function check(page) {
  const add = page.getByRole('button', { name: '添加部署位置' });
  const rows = page.locator('.monitor-location-editor');
  const first = rows.nth(0);
  const second = rows.nth(1);
  const server = first.getByLabel('服务器');
  const name = page.getByLabel('服务名称');
  await add.click();
  await server.selectOption('A');
  await first.getByText('正在读取', { exact: false }).waitFor();
  await server.selectOption('B');
  await first.getByText('Docker · 不可用').waitFor();
  await page.evaluate(() => window.resolveA());
  await first.getByLabel('实例状态').selectOption('RUNNING');
  await first.getByText('没有符合筛选条件的实例。').waitFor();
  await first.getByRole('button', { name: '清空筛选' }).click();
  await first.getByLabel('查找实例').fill('bar@');
  await first.getByLabel('查找实例').press('Enter');
  await first.getByRole('button', { name: /foo.bar@blue.service/ }).click();
  assert.equal(
    await first.getByRole('textbox', { name: '单元名' }).inputValue(),
    'foo.bar@blue.service',
  );
  assert.equal(await name.inputValue(), 'foo.bar@blue');
  await server.selectOption('A');
  await first.getByRole('button', { name: /shop-api-1/ }).click();
  assert.equal(await name.inputValue(), 'shop-api-1');
  assert.equal(await first.getByRole('textbox', { name: '容器名' }).inputValue(), 'shop-api-1');
  await name.fill('订单服务');
  await server.selectOption('B');
  await first.getByRole('button', { name: /foo.bar@blue.service/ }).click();
  assert.equal(await name.inputValue(), '订单服务');

  await add.click();
  await second.getByLabel('服务器').selectOption('C');
  await second.getByText('没有读取此服务器实例的权限。').waitFor();
  await second.getByRole('textbox', { name: '容器名' }).fill('manual');
  await second.getByLabel('服务器').selectOption('A');
  assert.equal(await second.getByRole('textbox', { name: '容器名' }).inputValue(), '');
  await second.getByText('systemd · 不可用').waitFor();
  await second.getByLabel('实例类型').selectOption('DOCKER');
  await second.getByLabel('查找实例').fill('SHOPPING');
  await second.getByRole('button', { name: '刷新实例' }).click();
  await second.getByRole('button', { name: /shop-api-1/ }).waitFor();
  await second.getByLabel('查找实例').fill('example:v4');
  await page.setViewportSize({ width: 390, height: 844 });
  assert(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth));
  await second.getByRole('button', { name: /shop-api-1/ }).click();
  assert.equal(await second.getByRole('textbox', { name: '容器名' }).inputValue(), 'shop-api-1');
  assert.deepEqual(await page.evaluate(() => window.posts), []);
  await page.getByRole('button', { name: '保存', exact: true }).click();
  const posts = await page.evaluate(() => window.posts);
  assert.equal(posts.length, 1);
  const [[path, record]] = posts;
  assert.equal(path, '/service-monitors');
  assert.deepEqual(record, {
    name: '订单服务',
    locations: [
      {
        serverId: 'B',
        type: 'SYSTEMD',
        selector: { kind: 'SYSTEMD_UNIT', unit: 'foo.bar@blue.service' },
        monitorEnabled: true,
        logsEnabled: true,
        alertsEnabled: false,
      },
      {
        serverId: 'A',
        type: 'DOCKER',
        selector: { kind: 'CONTAINER_NAME', name: 'shop-api-1' },
        monitorEnabled: true,
        logsEnabled: true,
        alertsEnabled: false,
      },
    ],
  });
  await page.evaluate((data) => window.openEditor({ ...data, id: 'saved' }), record);
  await page.getByText('编辑服务监控', { exact: true }).waitFor();
  assert.equal(await first.getByLabel('服务器').inputValue(), 'B');
  assert.equal(await second.getByRole('textbox', { name: '容器名' }).inputValue(), 'shop-api-1');
  assert.equal(await page.locator('.runtime-picker').count(), 0);
  await server.selectOption('A');
  await first.getByRole('button', { name: /shop-api-1/ }).click();
  assert.equal(await name.inputValue(), '订单服务');
  await name.fill('');
  await first.getByRole('button', { name: '选择已有实例' }).click();
  await first.getByRole('button', { name: /shop-api-1/ }).click();
  assert.equal(await name.inputValue(), 'shop-api-1');
  await page.evaluate(() =>
    window.openEditor(null, 'serverId=B&type=SYSTEMD&instance=nginx.service'),
  );
  await first.getByRole('textbox', { name: '单元名' }).waitFor();
  assert.equal(await name.inputValue(), 'nginx');
  assert.equal(await first.getByRole('textbox', { name: '单元名' }).inputValue(), 'nginx.service');
  await add.click();
  await second.getByLabel('服务器').selectOption('A');
  await second.getByRole('button', { name: /shop-api-1/ }).click();
  assert.equal(await name.inputValue(), 'nginx');
  assert.equal(await page.evaluate(() => window.posts.length), 1);
  console.log(
    'PASS runtime picker: stale responses, partial outages, manual entry, 403, filters, mixed locations and save/reopen',
  );
}

browserFixture(fixture, check).catch((error) => {
  console.error(error);
  process.exitCode = 1;
});
