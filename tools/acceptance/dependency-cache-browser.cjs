const assert = require('node:assert/strict');
const { browserFixture } = require('./web-fixture.cjs');
const fixture = `
 import {createRoot} from 'react-dom/client';
 import {useState} from 'react';
 import {DependencyCacheSettings} from './pages/execution-graph/editor/DependencyCacheSettings';
 import {RunExecutionEvidence} from './pages/execution-graph/run/RunExecutionEvidence';
 import './styles.css';
 const item={nodes:[{nodeId:'build',name:'前端构建'}],dependencyCaches:[{nodeId:'build',durationMs:483,cache:{status:'HIT',tool:'NPM',restoredBytes:365,savedBytes:365}}]};
 function Example(){
   const [value,update]=useState();
   window.config=value;
   return <><DependencyCacheSettings value={value} onChange={update} canEdit/><RunExecutionEvidence item={item}/></>
 }
 createRoot(document.getElementById('root')).render(<Example/>)
`;
async function check(page) {
  const enable = page.getByLabel(/在安装命令中使用/);
  assert.equal(await enable.isChecked(), false);
  await enable.check();
  const file = page.getByLabel(/锁文件（相对/);
  assert.equal(await file.inputValue(), 'package-lock.json');
  await page.getByLabel('工具链版本标识').fill('node22-npm11');
  await page.getByLabel(/缓存容量上限/).fill('16');
  assert.deepEqual(await page.evaluate(() => window.config), {
    tool: 'NPM',
    toolchain: 'node22-npm11',
    lockFile: 'package-lock.json',
    maxMiB: 16,
    expireDays: 7,
  });
  await page.getByLabel('依赖工具').selectOption('NUGET');
  assert.equal(await file.inputValue(), 'packages.lock.json');
  await page.getByLabel('依赖工具').selectOption('MAVEN');
  assert.equal(await file.inputValue(), 'deps.sha256');
  await enable.uncheck();
  assert.equal(await page.evaluate(() => window.config), undefined);
  await page.getByText(/前端构建 · NPM 依赖缓存 · 已命中/).waitFor();
  await page.getByText(/恢复 365 字节.*0.48 秒/).waitFor();
}
browserFixture(fixture, check).then(() =>
  console.log('Dependency cache defaults, tool bindings and hit evidence OK'),
);
