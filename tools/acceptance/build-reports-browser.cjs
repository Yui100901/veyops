const assert = require('node:assert/strict');
const { browserFixture } = require('./web-fixture.cjs');
const fixture = `
import {createRoot} from 'react-dom/client';
import {useState} from 'react';
import {ReportSettings} from './pages/execution-graph/editor/ReportSettings';
import {RunExecutionEvidence} from './pages/execution-graph/run/RunExecutionEvidence';
import './styles.css';
const a={nodeId:'check',serverId:'one',serverName:'运行机 A',attempt:2};
const reports=[{...a,format:'JUNIT',passed:17,failed:1,skipped:2,durationMs:1560,failedCases:[8]},
{...a,format:'COBERTURA',lines:4,covered:3,previousPercent:50},
{...a,serverId:'two',serverName:'运行机 B',format:'JUNIT',required:true,issue:'UNCHANGED'}];
function Page(){
 const [specs,setSpecs]=useState();
 window.specs=specs;
 return <><ReportSettings canEdit directory="api" reports={specs} onChange={setSpecs}/>
 <RunExecutionEvidence item={{nodes:[{nodeId:'check',name:'单元测试'}], reports}}/></>
}
createRoot(document.getElementById('root')).render(<Page/>);
`;
async function check(page) {
  const option = page.getByLabel('JUnit 测试报告', { exact: true });
  assert.equal(await option.isChecked(), false);
  await option.check();
  const path = page.getByLabel('JUnit 测试报告路径');
  assert.equal(await path.inputValue(), 'api/reports/junit.xml');
  await path.fill('api/out/test.xml');
  await page.getByLabel(/必须收集JUnit/).check();
  assert.deepEqual(await page.evaluate(() => window.specs), [
    { format: 'JUNIT', path: 'api/out/test.xml', required: true },
  ]);
  await option.uncheck();
  assert.equal(await page.evaluate(() => window.specs), undefined);
  await page.getByText('通过 17 · 失败 1 · 跳过 2', { exact: true }).waitFor();
  await page.getByText(/单元测试 · 运行机 B/).waitFor();
  await page.getByText(/序号 · 8/).waitFor();
  await page.getByText(/75.00%.*\+25.00/).waitFor();
  await page.getByText(/必需 · 本次命令没有更新报告/).waitFor();
}
browserFixture(fixture, check).then(() =>
  console.log('Report configuration, scoped summaries, retry and coverage delta OK'),
);
