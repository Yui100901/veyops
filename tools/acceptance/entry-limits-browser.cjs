const assert = require('node:assert/strict');
const { browserFixture } = require('./web-fixture.cjs');
const fixture = `
 import {useState} from 'react';
 import {createRoot} from 'react-dom/client';
 import {RetryPolicy} from './pages/execution-graph/editor/RetryPolicy';
 import {RunExecutionEvidence} from './pages/execution-graph/run/RunExecutionEvidence';
 import './styles.css';
 function Test(){
   const [value,set]=useState();
   window.get=()=>value;
   return <><RetryPolicy canEdit retry={value} onChange={set}/>
   <RunExecutionEvidence item={{nodes:[{nodeId:'x',name:'接口检查'}],executionLimit:{timeoutSeconds:300,expiresAt:1700000000000,timedOut:true,nodeIds:['x']},stepAttempts:[{nodeId:'x',attempt:1,status:'FAILED',exitCode:75},{nodeId:'x',attempt:2,status:'SUCCESS',exitCode:0}]}}/></>
 }
 createRoot(document.getElementById('root')).render(<Test/>)
`;
async function check(page) {
  const enabled = page.getByRole('checkbox');
  assert.equal(await enabled.isChecked(), false);
  await enabled.check();
  await page.getByLabel('最多重试次数').fill('3');
  await page.getByLabel(/首次退避/).fill('10');
  await page.getByLabel(/可重试退出码/).fill('41,75');
  assert.deepEqual(await page.evaluate(() => window.get()), {
    safeToRepeat: true,
    count: 3,
    backoffSeconds: 10,
    exitCodes: [41, 75],
  });
  await enabled.uncheck();
  assert.equal(await page.evaluate(() => window.get()), undefined);
  await page.getByText('整链超时 · 接口检查').waitFor();
  await page.getByText('步骤重试记录').click();
  await page.getByText(/退出码 75/).waitFor();
  await page.getByText(/退出码 0/).waitFor();
}
browserFixture(fixture, check).then(() =>
  console.log('Entry retry controls, deadline and attempt evidence OK'),
);
