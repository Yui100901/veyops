const assert = require('node:assert/strict');
const { browserFixture } = require('./web-fixture.cjs');
const fixture = `
 import {createRoot} from 'react-dom/client';
 import {RunRetention} from './pages/settings/RunRetention';
 import './styles.css';
 const settings={automatic:false,defaults:{history:{mode:'DISABLED'},logs:{mode:'DISABLED'}},projects:{}};
 window.calls=[];
 window.fetch=async(url,init={})=>{
   const body=init.body?JSON.parse(init.body):{};
   window.calls.push({url,body,method:init.method});
   let data={standalone:true,projects:[{id:'p',name:'演练'}],revision:'',settings};
   if (url.endsWith('/preview')) data={previewHash:'v1',groups:1,history:3,logs:2,estimatedBytes:1048576,skipped:{'线上版本':4},batchSize:50};
   if (init.method==='PUT') data={revision:'saved',settings:body.settings};
   if (url.endsWith('/execute')) data={history:3,logs:1,deferred:1,remaining:0};
   return Response.json({data});
 };
 createRoot(document.getElementById('root')).render(<RunRetention onClose={()=>{}}/>);
`;
async function check(page) {
  const button = (name) => page.getByRole('button', { name, exact: true });
  const preview = button('预览全部项目'),
    save = button('保存策略'),
    execute = button('执行本次清理');
  await page.getByLabel('编辑范围').selectOption('p');
  assert.equal(await page.getByLabel('运行历史保留方式').inputValue(), 'INHERIT');
  await page.getByLabel('任务日志保留方式').selectOption('DAYS');
  assert(await save.isDisabled());
  await preview.click();
  await page.getByText('线上版本', { exact: true }).waitFor();
  await page.getByText(/1.00 MiB/).waitFor();
  await page.getByLabel('任务日志保留天数').fill('7');
  assert(await save.isDisabled());
  await preview.click();
  await save.click();
  await page.getByText(/策略已保存/).waitFor();
  const put = await page.evaluate(() => window.calls.find((c) => c.method === 'PUT').body);
  assert.deepEqual(put.settings.projects.p, {
    history: { mode: 'INHERIT' },
    logs: { mode: 'DAYS', value: 7 },
  });
  assert.equal(put.settings.automatic, false);
  assert(await execute.isDisabled());
  await preview.click();
  await page.getByLabel(/确认按已保存策略执行/).check();
  await execute.click();
  await page.getByText(/延期 1 份/).waitFor();
  assert.deepEqual(await page.evaluate(() => window.calls.at(-1).body), {
    revision: 'saved',
    previewHash: 'v1',
  });
}
browserFixture(fixture, check).then(() =>
  console.log('Run retention preview, change and execution OK'),
);
