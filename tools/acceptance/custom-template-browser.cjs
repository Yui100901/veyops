// Browser fixture for the actual dialog and editor. No calls to an external API.
const assert = require('node:assert/strict');
const { browserFixture } = require('./web-fixture.cjs');

const fixture = `
 import { createRoot } from 'react-dom/client';
 import { ExecutionGraphTemplateDialog } from './pages/execution-graph/editor/ExecutionGraphTemplateDialog';
 import './styles.css';
 import './pages/execution-graph/execution-graph.css';
 const project = {id:'p',name:'示例项目',repositories:[],services:[],environments:[]};
 const canvas = {
   model:'FLOW_V2', templates:[],
   nodes:['a','b'].flatMap((id,i)=>[
    {id,name:i?'部署站点':'构建站点',type:'START',start:{environmentEntries:i?[
      {kind:'VARIABLE',key:'MODE',value:'private-value'},
      {kind:'VARIABLE',key:'KEY',credentialId:'private-key'},
    ]:[]}},
    {id:id+'-log',name:'记录',type:'LOG',message:'test'},
    {id:id+'-end',name:'结束',type:'END'},
   ]),
   edges:['a','b'].flatMap(id=>[{from:id,to:id+'-log'},{from:id+'-log',to:id+'-end'}]),
   endpoints:['a','b'].map(id=>({startId:id,endId:id+'-end'})),
 };
 const trigger = {id:'old',flowId:'b',kind:'UPSTREAM',name:'构建成功',upstreamFlowId:'a',upstreamStatus:'SUCCESS',enabled:true,secret:'private-token',receivePath:'/graph-webhooks/private-callback'};
 const reply = data=>Response.json({data});
 const saved = new Map();
 window.writes=[];
 window.fetch = async (url,{method,body}={})=>{
   const path=url.split('?')[0];
   const id=path.split('/').at(-1);
   if (id==='catalog')return reply(path.endsWith('templates/catalog')?[]:{});
   if (id==='triggers')return reply([trigger]);
   if (id==='custom-templates')return reply([...saved.values()]);
   if (id==='preview')return reply({parameters:[],options:{},problems:[],canvas,triggers:[{...trigger,enabled:false}],previewKey:'verified'});
   if (id==='apply'){writes.push([method,JSON.parse(body)]);return reply({startId:'copy'})}
   if (method==='PUT'){
    const value={...JSON.parse(body),id,revision:'revision',entryCount:1};
    saved.set(id,value);
    writes.push([method,value]);return reply(value);
   }
   if (method==='DELETE'){saved.delete(id);writes.push([method,id]);return reply({success:true})}
   return reply(saved.get(id)??[]);
 };
 window.addEventListener('veyops:open-agent',e=>window.agent=e.detail);
 createRoot(document.getElementById('root')).render(
  <ExecutionGraphTemplateDialog path="/projects/p/execution-graph" canvas={canvas} project={project} revision={2} dirty={false} isAdmin close={()=>{}} applied={id=>window.applied=id} insert={()=>{throw Error('unexpected insertion')}} />
 );
`;

async function check(page) {
  const button = (name) => page.getByRole('button', { name, exact: true });
  const writes = () => page.evaluate(() => window.writes);
  await button('自定义').click();
  await button('新建空白模板').click();
  await page.getByLabel('模板名称').fill('取消的模板');
  await button('取消编辑').click();
  assert.deepEqual(await writes(), []);
  await button('从当前画布另存').click();
  await page.getByRole('checkbox', { name: '部署站点' }).check();
  await page
    .getByText(/使用时重新绑定上游/)
    .first()
    .waitFor();
  await button('编辑所选执行链').click();
  await page.getByLabel('模板名称').fill('外部上游部署');
  for (const width of [1440, 680]) {
    await page.setViewportSize({ width, height: 800 });
    const overflow = await page
      .locator('dialog[open]')
      .first()
      .evaluate((d) => d.scrollWidth - d.clientWidth);
    assert.ok(overflow <= 2, 'dialog overflows by ' + overflow);
  }
  await button('保存模板').click();
  await button('编辑').click();
  const [[verb, first]] = await writes();
  assert.equal(verb, 'PUT');
  assert.equal(first.canvas.nodes.length, 3);
  assert.equal(first.triggers[0].upstreamFlowId, 'a');
  assert.equal(first.triggers[0].enabled, false);
  assert.ok(!JSON.stringify(first).includes('private-'));
  assert.equal(await page.getByLabel('模板名称').inputValue(), '外部上游部署');
  await page.getByLabel('模板名称').fill('副本');
  await button('另存副本').click();
  await page.getByText('副本 · 1 个入口', { exact: true }).waitFor();
  assert.notEqual((await writes())[1][1].id, first.id);
  await button('删除').last().click();
  await button('取消').click();
  assert.equal((await writes()).length, 2);
  await button('删除').last().click();
  await button('删除模板').click();
  await page.getByText('副本 · 1 个入口', { exact: true }).waitFor({ state: 'hidden' });
  await button('使用模板').click();
  await button('取消预览').click();
  assert.equal((await writes()).length, 3);
  await button('请 AI 分析填参').click();
  assert.ok((await page.evaluate(() => window.agent.prompt)).includes('外部上游部署'));
  await button('使用模板').click();
  await button('确认追加到草稿').click();
  await page.waitForFunction(() => window.applied === 'copy');
  const request = (await writes())[3][1];
  assert.equal(request.expectedRevision, 2);
  assert.equal(request.previewKey, 'verified');
  assert.equal(request.canvas, undefined);
}
browserFixture(fixture, check)
  .then(() => console.log('custom template dialog passed'))
  .catch((err) => {
    console.error(err);
    process.exitCode = 1;
  });
