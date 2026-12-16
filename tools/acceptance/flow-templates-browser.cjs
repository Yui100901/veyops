// Render actual template controls in isolation. No live credentials, remote requests or commands.
const assert = require('node:assert/strict');
const { browserFixture } = require('./web-fixture.cjs');

const fixture = `
  import { createRoot } from 'react-dom/client';
  import { ExecutionGraphTemplateDialog } from './pages/execution-graph/editor/ExecutionGraphTemplateDialog';
  import './styles.css';
  import './pages/execution-graph/execution-graph.css';
  import './pages/execution-graph/editor/execution-graph-editor.css';
  const root = createRoot(document.getElementById('root'));
  const project={id:'project',repositories:[],services:[],environments:[]};
  const canvas={model:'FLOW_V2',nodes:[{name:'已有构建',type:'START',id:'src'},{id:'out',type:'END',finish:{artifacts:[{artifactDefinitionId:'site'}]}}],edges:[],templates:[],endpoints:[{startId:'src',endId:'out'}]};
  const choices = [['BUILD_DISTRIBUTE','构建成功后自动部署',2],['FROM_UPSTREAM','使用已有上游部署',1],['SPLIT_DEPLOY','一次构建，分路部署',3],['HISTORY_DEPLOY','历史部署',1]];
  const reply = data => Response.json({data});
  window.requests=[];
  window.fetch = async (url, options) => {
    if(url.endsWith('/draft/templates/catalog')) return reply(choices.map(([id,name,num])=>({id,name,description:'配置模板',entries:Array(num).fill({})})));
    if(url.endsWith('/catalog')) return reply({flowTemplates:[]});
    if(url.endsWith('/servers'))return reply(['A','B','C'].map(id=>({id,name:'服务器'+id,host:id+'.invalid'})));
    if(url.endsWith('/artifact-definitions'))return reply(['site','api'].map(id=>({id,name:id,slug:id,kind:'DIRECTORY',environmentVariable:'VEYOPS_ARTIFACT_'+id.toUpperCase()})));
    if(options.method==='POST'){
      const body=JSON.parse(options.body);
      requests.push({url,body});
      if(url.endsWith('/preview'))return reply({
        startId:'a',previewKey:'proof',triggers:[{kind:'UPSTREAM',flowId:'b',upstreamFlowId:'a'}],
        canvas:{...canvas,endpoints:[{startId:'a',endId:'a-out'},{startId:'b',endId:'b-out'}],nodes:[
          {type:'START',id:'a',name:'构建',start:{execution:{serverIds:['A']}}},
          {type:'END',id:'a-out',finish:{artifacts:[{artifactDefinitionId:'site'}]}},
          {type:'START',id:'b',name:'部署',start:{execution:{serverIds:['B','C']},artifacts:[{artifactDefinitionId:'site',source:'UPSTREAM'}]}},
          {type:'END',id:'b-out'}]}});
      return reply({startId:'result'});
    }
    return reply([]);
  };
  window.addEventListener('veyops:open-agent',e=>window.assistance=e.detail);
  window.reopen=(flags={})=>root.render(<ExecutionGraphTemplateDialog key={Math.random()} path="/graph" project={project} canvas={canvas} revision={4} dirty={false} isAdmin insert={()=>{throw Error('unexpected local insert')}} close={()=>root.render(null)} applied={(id)=>{window.applied=id;root.render(null)}} {...flags}/>);
  reopen();
`;

async function check(page) {
  const button = (name) => page.getByRole('button', { name });
  await button(/构建成功后自动部署/).click();
  async function select(label, hosts) {
    await button(label).click();
    for (const host of hosts)
      await page.getByRole('menuitemcheckbox', { name: new RegExp('服务器' + host) }).click();
    await page.keyboard.press('Escape');
  }
  await select(/构建服务器/, ['A']);
  await page.getByLabel(/site · DIRECTORY/).check();
  await page.getByLabel(/构建命令/).fill('make build');
  await select(/部署服务器/, ['B', 'C']);
  await page.getByLabel(/部署命令/).fill('echo private-test-script');
  await button('预览执行流').click();
  await page.getByText('构建 成功 → 部署（暂停）').waitFor();
  await page.getByText(/服务器B、服务器C/).waitFor();
  const first = await page.evaluate(() => requests[0].body);
  assert.equal(first.expectedRevision, 4);
  assert.deepEqual(first.parameters.serverIds, ['A']);
  assert.deepEqual(first.parameters.artifactIds, ['site']);
  assert.deepEqual(first.parameters.downstream[0].serverIds, ['B', 'C']);
  assert.deepEqual(first.parameters.downstream[0].artifactSlugs, ['site']);
  await button('修改参数').click();
  assert.equal(await page.getByLabel(/部署命令/).inputValue(), 'echo private-test-script');
  await button('让 AI 填写').click();
  assert.equal(await page.evaluate(() => requests.length), 1);
  const prompt = await page.evaluate(() => assistance.prompt);
  assert.match(prompt, /BUILD_DISTRIBUTE/);
  assert.doesNotMatch(prompt, /private-test-script|make build/);
  await page.evaluate(() => reopen());
  await button(/使用已有上游部署/).click();
  await page.getByLabel(/上游构建入口/).selectOption('src');
  await page.getByLabel(/site · DIRECTORY/).check();
  assert.equal(await page.getByLabel(/api · DIRECTORY/).count(), 0);
  assert.equal(await page.getByLabel(/构建命令/).count(), 0);
  await page.setViewportSize({ width: 390, height: 844 });
  await select(/部署服务器/, ['B']);
  await page.getByLabel(/部署命令/).fill('echo ok');
  assert(await page.locator('dialog').evaluate((d) => d.scrollWidth <= d.clientWidth + 1));
  await button('预览执行流').click();
  await button('追加并保存草稿').click();
  await page.waitForFunction(() => window.applied === 'result');
  const submitted = await page.evaluate(() => requests.at(-1).body);
  assert.equal(submitted.previewKey, 'proof');
  assert.equal(submitted.parameters.triggers[0].upstreamFlowId, 'src');
  assert.deepEqual(submitted.parameters.artifactInputs, [
    { source: 'UPSTREAM', artifactDefinitionId: 'site' },
  ]);
  assert.equal(submitted.parameters.repositoryId, undefined);
  await page.evaluate(() => reopen({ dirty: true }));
  await button(/历史部署/).click();
  assert(await button('预览执行流').isDisabled());
  await page.evaluate(() => reopen({ isAdmin: false }));
  await button(/一次构建/).click();
  assert(await button('预览执行流').isDisabled());
  assert.equal(await page.evaluate(() => requests.length), 3);
  console.log(
    'PASS template dialog, server picker, upstream references, preview, AI handoff and revision guards',
  );
}
browserFixture(fixture, check).catch((err) => {
  console.error(err);
  process.exitCode = 1;
});
