const assert = require('node:assert/strict');
const { browserFixture } = require('./web-fixture.cjs');
const fixture = `
import {createRoot} from 'react-dom/client'
import {useState} from 'react'
import {SourceOptions} from './pages/execution-graph/editor/SourceOptions'
import './styles.css'
function Example(){
  const [value,setValue]=useState({id:'a',repositoryId:'parent'})
  window.config=value
  return <SourceOptions source={value} canEdit repositories={[{id:'parent',name:'项目',cloneUrl:'https://git.example/team/a.git'},{id:'child',name:'库'}]} onChange={patch=>setValue({...value,...patch})}/>
}
createRoot(document.getElementById('root')).render(<Example/>)
`;
async function check(page) {
  const snapshot = () => page.evaluate(() => window.config);
  await page.locator('summary').click();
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
