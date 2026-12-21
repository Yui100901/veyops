// Use the real draft editor and manual launch form. All traffic stays inside the fixture.
const assert = require('node:assert/strict');
const { browserFixture } = require('./web-fixture.cjs');
const fixture = `
 import {createRoot} from 'react-dom/client';
 import {useState} from 'react';
 import {ExecutionGraphStart} from './pages/execution-graph/run/ExecutionGraphRun';
 import {EntryParameterEditor} from './pages/execution-graph/EntryParameters';
 import './styles.css';
 import './pages/execution-graph/execution-graph.css';
 const root=createRoot(document.getElementById('root'));
 const project={id:'project',name:'test',repositories:[],services:[],environments:[]};
 const parameters=[{key:'MODE',label:'构建方式',kind:'SELECT',required:true,options:['fast','full']},{key:'SKIP',kind:'BOOLEAN',defaultValue:true},{key:'NOTE',kind:'TEXT',help:'版本说明',defaultValue:'stable'},{key:'UNSET',kind:'TEXT'}];
 const flow={id:'start',name:'build',model:'FLOW_V2',nodes:[{id:'start',type:'START',name:'build',start:{execution:{serverId:'host'},parameters}},{id:'end',type:'END',name:'end'}],edges:[{from:'start',to:'end'}]};
 const reply=data=>Response.json({data});
 window.requests=[];
 window.fetch=async (url,init)=>{
   if(url.endsWith('/servers'))return reply([{id:'host',name:'test'}]);
   if(url.endsWith('/preview')){
     const body=JSON.parse(init.body); requests.push(body);
     return reply({version:1,configurationHash:'hash',parameters:{},parameterSources:{},routing:[],nodes:[],scripts:[],checkouts:[],gates:[],deliveries:[],executionPlan:{targets:[],settings:[],environmentFiles:[],variables:[],deferred:[]},simplified:{location:'TARGET',serverId:'host',serverName:'test',sources:[],finish:{workspaceRetention:'ALWAYS_CLEAN'},runtimeInputs:[{key:'SKIP',value:false,source:'INPUT'},{key:'NOTE',value:'',source:'INPUT'}]}});
   }
   return reply([]);
 };
 function Edit(){
   const [args,setArgs]=useState([]);
   window.args=args;
   return <EntryParameterEditor variables={['CHANNEL']} canEdit parameters={args} change={setArgs}/>;
 }
 window.run=()=>root.render(<ExecutionGraphStart version={1} project={project} flow={flow} path="/graph" onRun={()=>{}} workbenchScope={{}}/>);
 root.render(<Edit/>);
`;
async function check(page) {
  await page.getByText('运行参数（可选）').click();
  await page.getByLabel('复用普通变量').selectOption('CHANNEL');
  await page.getByRole('combobox', { name: /类型/ }).selectOption('BOOLEAN');
  assert.deepEqual(await page.evaluate(() => JSON.parse(JSON.stringify(args))), [
    { key: 'CHANNEL', useVariable: true, kind: 'BOOLEAN' },
  ]);
  await page.evaluate(() => run());
  const preview = page.getByRole('button', { name: '预览运行' });
  await preview.waitFor();
  assert.equal(await preview.isDisabled(), true);
  await page.getByLabel('构建方式（必填）').selectOption({ label: 'fast' });
  await page.getByLabel('SKIP', { exact: true }).selectOption('false');
  await page.getByRole('button', { name: '使用空字符串' }).first().click();
  await preview.click();
  await page.getByText('本次运行参数').waitFor();
  assert.deepEqual(await page.evaluate(() => requests[0].inputs.parameters), {
    'input:MODE': 'fast',
    'input:SKIP': false,
    'input:NOTE': '',
  });
  await page.getByRole('button', { name: '返回修改参数' }).click();
  await page.getByLabel('SKIP', { exact: true }).selectOption('');
  await page.getByLabel('NOTE', { exact: true }).fill('release');
  await preview.click();
  await page.getByText('本次运行参数').waitFor();
  assert.deepEqual(await page.evaluate(() => requests[1].inputs.parameters), {
    'input:MODE': 'fast',
    'input:NOTE': 'release',
  });
}
browserFixture(fixture, check).then(() => console.log('Entry parameters OK'));
