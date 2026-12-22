const assert = require('node:assert/strict');
const { browserFixture } = require('./web-fixture.cjs');
const fixture = `
import {createRoot} from 'react-dom/client'
import {useState} from 'react'
import {LFSReceipt} from './pages/execution-graph/run/ExecutionGraphPreview'
import {SourceOptions} from './pages/execution-graph/editor/SourceOptions'
import './styles.css'
function Example(){
  const [value,setValue]=useState({id:'a',repositoryId:'parent'})
  window.config=value
  return <><LFSReceipt info={{files:1,bytes:3200,complete:true}}/><SourceOptions source={value} canEdit repositories={[{id:'parent',name:'项目',cloneUrl:'https://git.example/team/a.git'},{id:'child',name:'库'}]} onChange={patch=>setValue({...value,...patch})}/></>
}
createRoot(document.getElementById('root')).render(<Example/>)
`;
async function check(page) {
  const snapshot = () => page.evaluate(() => window.config);
  await page.locator('summary').click();
  await page.getByText(/Git LFS · 1 个文件 · 3,200 字节 · 完整性已确认/).waitFor();
  const lfs = page.getByLabel(/下载并校验此仓库/);
  assert.equal(await lfs.isChecked(), false);
  await lfs.check();
  assert.equal((await snapshot()).lfs, true);
  await lfs.uncheck();
  assert.equal((await snapshot()).lfs, undefined);
  assert.equal((await snapshot()).submodules, undefined);
  await page.getByRole('button', { name: '添加子模块' }).click();
  await page.getByLabel(/子模块路径/).fill('libs/client');
  assert.equal(await page.getByRole('option', { name: '项目', exact: true }).count(), 0);
  await page.getByLabel('子仓库').selectOption('child');
  assert.deepEqual((await snapshot()).submodules, [{ path: 'libs/client', repositoryId: 'child' }]);
  await page.getByRole('button', { name: '移除子模块 1' }).click();
  assert.equal((await snapshot()).submodules, undefined);
}
browserFixture(fixture, check).then(() =>
  console.log('Optional source settings and independent repository choices OK'),
);
