const assert = require('node:assert/strict');
const { browserFixture } = require('./web-fixture.cjs');
const fixture = `
 import {createRoot} from 'react-dom/client';
 import {ExecutionGraphTriggerEditor} from './pages/execution-graph/editor/ExecutionGraphTriggerEditor';
 import './styles.css';
 const rule={id:'test',kind:'WEBHOOK',name:'api',webhookProtocol:'GITEA',enabled:false,flowId:'start',sourceId:'code'};
 const sources=[{id:'code',repositoryId:'app',ref:{kind:'BRANCH',value:'main'}},{id:'tool',repositoryId:'tools'}];
 const flows=[{id:'start',name:'entry',fixedExecutionServerCount:1,sources}];
 window.fetch=async(url,init={})=>{
   if (url.endsWith('/preflight')) window.body=JSON.parse(init.body);
   return Response.json({data:{eligible:true,version:2,nextTimes:[]}});
 };
 createRoot(document.getElementById('root')).render(<ExecutionGraphTriggerEditor path="/rules" project={{id:"project",repositories:[{id:"app",name:"App"},{id:"tools",name:"Tools"}]}} rule={rule} startId="start" flows={flows} latestVersion={2} />);
`;
async function check(page) {
  const choose = page.getByLabel('推送范围');
  await choose.selectOption('filter');
  await page.getByLabel('允许分支', { exact: true }).fill('main\nrelease/*');
  await page.getByLabel('排除分支', { exact: true }).fill('release/tmp');
  await page.getByLabel('包含路径').fill('api/**');
  await page.getByLabel('排除路径').fill('api/docs/**');
  await page.getByText('模拟推送匹配').click();
  await page.getByLabel(/模拟变更文件/).fill('api/docs/test.md\nweb/version');
  await page.getByText(/忽略 · 无匹配路径/).waitFor();
  await page.getByLabel('模拟分支').fill('release/tmp');
  await page.getByText(/忽略 · 分支命中/).waitFor();
  await page.getByLabel('模拟分支').fill('release/2026');
  await page.getByLabel(/模拟变更文件/).fill('api/service\nweb/service');
  await page.getByText(/命中 · 有 1 个路径/).waitFor();
  const check = page.getByRole('button', { name: '预检', exact: true });
  await check.click();
  await page.waitForFunction(() => window.body?.pushFilter);
  const sent = await page.evaluate(() => window.body);
  assert.equal(sent.sourceId, 'code');
  assert.deepEqual(sent.pushFilter, {
    branches: ['main', 'release/*'],
    excludeBranches: ['release/tmp'],
    paths: ['api/**'],
    excludePaths: ['api/docs/**'],
  });
  await choose.selectOption('semver');
  await check.click();
  await page.waitForFunction(() => window.body?.tagPattern === 'SEMVER');
  assert.equal(await page.evaluate(() => window.body.pushFilter), undefined);
}
browserFixture(fixture, check).then(() =>
  console.log('Gitea Push filter preview and preflight OK'),
);
