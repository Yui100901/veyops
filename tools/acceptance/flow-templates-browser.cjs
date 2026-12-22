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
  const choices = [['BUILD_DEPLOY','构建并部署',1],['BUILD_ONLY','仅构建登记',1],['BUILD_DISTRIBUTE','构建成功后自动部署',2],['FROM_UPSTREAM','使用已有上游部署',1],['SPLIT_DEPLOY','一次构建，分路部署',3],['HISTORY_DEPLOY','历史部署',1]];
  const reply = data => Response.json({data});
  window.requests=[];
  window.fetch = async (url, options) => {
    if(url.endsWith('/services/s/repositories'))return reply([{repositoryId:'repo',isPrimary:true,repoPath:'frontend'}]);
    if(url.endsWith('/draft/templates/catalog')) return reply(choices.map(([id,name,num])=>({id,name,description:'配置模板',entries:Array(num).fill({})})));
    if(url.endsWith('/catalog')) return reply({flowTemplates:[]});
    if(url.endsWith('/servers'))return reply(['A','B','C'].map(id=>({id,name:'服务器'+id,host:id+'.invalid'})));
    if(url.endsWith('/artifact-definitions'))return reply(['site','api'].map(id=>({id,name:id,slug:id,kind:'DIRECTORY',environmentVariable:'VEYOPS_ARTIFACT_'+id.toUpperCase()})));
    if(options.method==='POST'){
      const body=JSON.parse(options.body);
      requests.push({url,body});
      if(url.endsWith('/append') && window.conflict) {
        window.conflict=false;
        return Response.json({error:{message:'草稿已变化'}},{status:409});
      }
      if(url.endsWith('/preview')&&body.templateId==='BUILD_DEPLOY')return reply({
        startId:'a',previewKey:'proof',targetReview:[{serverId:'A',protected:true}],
        canvas:{...canvas,edges:[{from:'a',to:'check'},{from:'check',to:'end'}],endpoints:[{startId:'a',endId:'end'}],nodes:[
          {type:'START',id:'a',name:'同机入口',start:{execution:{serverIds:['A']}}},
          {type:'FUNCTION',id:'check',name:'业务检查',operation:'CHECK',shell:{command:'make verify'}},
          {type:'END',id:'end',name:'结束'}]}});
      if(url.endsWith('/preview'))return reply({
        startId:'a',previewKey:'proof',targetReview:[{serverId:'B',automaticGrantRequired:true}],triggers:[{kind:'UPSTREAM',flowId:'b',upstreamFlowId:'a'}],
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
  await button('作业迁移').click();
  await button('示例 · 简单构建').click();
  await page.getByLabel('脚本依赖名称').fill('$(echo blocked)');
  await button('预览迁移映射').click();
  await page
    .getByRole('alert')
    .getByText(/只填简短/)
    .or(page.getByText(/只填简短/))
    .first()
    .waitFor();
  await page.getByLabel('脚本依赖名称').fill('python3');
  await page.getByLabel('参数名及类型').fill('PATH:TEXT');
  await button('预览迁移映射').click();
  await page.getByText(/不使用系统保留名/).waitFor();
  await button('示例 · 简单构建').click();
  await button('预览迁移映射').click();
  await page.getByText('BUILD_ONLY', { exact: true }).waitFor();
  await page.getByText(/实际提交读取 VEYOPS_GIT_COMMIT_SHA/).waitFor();
  await button('打开内置模板配置').click();
  assert.equal(await page.getByLabel(/构建命令/).inputValue(), '');
  await button('作业迁移').click();
  await button('示例 · 参数与跨机交付').click();
  await page.getByLabel('另需核对的插件行为').fill('private-plugin');
  await button('预览迁移映射').click();
  await page.getByText('BUILD_DISTRIBUTE', { exact: true }).waitFor();
  await page.getByText(/FLAVOR:SELECT/).waitFor();
  await page.getByText(/private-plugin/).waitFor();
  await page.getByText(/1 项暂不支持/).waitFor();
  await button('修改清单').click();
  await page.getByLabel('另需核对的插件行为').fill('');
  await button('预览迁移映射').click();
  await button('打开内置模板配置').click();
  assert.equal(await page.getByLabel(/构建命令/).inputValue(), '');
  assert.equal(await page.getByLabel(/部署命令/).inputValue(), '');
  assert.equal(await page.evaluate(() => requests.length), 0);
  await page.evaluate(() => reopen({ isAdmin: false }));
  await button('作业迁移').click();
  await button('示例 · 参数与跨机交付').click();
  await button('预览迁移映射').click();
  assert.equal(await button('打开内置模板配置').isDisabled(), true);
  await page.evaluate(() => reopen());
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
  await page.setViewportSize({ width: 1280, height: 900 });
  await page.evaluate(() =>
    reopen({
      quick: true,
      serviceId: 's',
      reloadDraft: async () => {
        window.reloaded = true;
        return true;
      },
      project: {
        id: 'project',
        repositories: [
          { id: 'repo', name: '应用', cloneUrl: 'https://example.invalid/group/app.git' },
        ],
        services: [{ id: 's', name: '站点' }],
        environments: [],
      },
    }),
  );
  const plan = page.getByLabel(/项目部署方式/);
  await page.getByLabel(/构建工作目录/).waitFor();
  assert.equal(await plan.inputValue(), 'BUILD_DEPLOY');
  assert.equal(await button('让 AI 填写').count(), 0);
  assert.equal(await page.getByLabel(/构建工作目录/).inputValue(), 'app/frontend');
  await select(/执行服务器/, ['A']);
  await page.getByLabel(/构建命令/).fill('make');
  await page.getByLabel(/部署命令/).fill('make deploy');
  await page.getByLabel(/部署后业务检查/).fill('make verify');
  await button('预览执行流').click();
  await page.getByText(/目标受生产保护/).waitFor();
  const same = await page.evaluate(() => requests.at(-1).body);
  assert.equal(same.parameters.repositoryId, 'repo');
  assert.equal(same.parameters.serviceId, 's');
  assert.equal(same.parameters.steps[0].directory, 'app/frontend');
  assert.equal(same.parameters.postDeployChecks[0].command, 'make verify');
  await page.evaluate(() => (window.conflict = true));
  await button('追加并保存草稿').click();
  await button('载入最新草稿并保留输入').click();
  assert.equal(await page.evaluate(() => window.reloaded), true);
  assert.equal(await page.getByLabel(/部署命令/).inputValue(), 'make deploy');
  await plan.selectOption('BUILD_DISTRIBUTE');
  await select(/构建服务器/, ['A']);
  await page.getByLabel(/site · DIRECTORY/).check();
  await page.getByLabel(/构建命令/).fill('make');
  await select(/部署服务器/, ['B']);
  await page.getByLabel(/部署命令/).fill('make deploy');
  await page.getByLabel(/部署后业务检查/).fill('make verify');
  await button('预览执行流').click();
  await page.getByText(/尚未授权自动执行/).waitFor();
  const cross = await page.evaluate(() => requests.at(-1).body);
  assert.equal(cross.parameters.downstream[0].postDeployChecks[0].command, 'make verify');
  assert.equal(cross.parameters.downstream[0].serviceId, 's');
  assert.equal(cross.parameters.serviceId, undefined);
  await button('修改参数').click();
  await plan.selectOption('HISTORY_DEPLOY');
  assert.equal(await page.getByLabel(/构建命令/).count(), 0);
  await page.getByLabel(/site · DIRECTORY/).check();
  await page.getByLabel(/部署命令/).fill('make rollback');
  await button('预览执行流').click();
  await button('追加并保存草稿').waitFor();
  assert.equal(
    await page.evaluate(() => requests.at(-1).body.parameters.artifactInputs[0].source),
    'RUN_PARAMETER',
  );
  await page.keyboard.press('Escape');
  assert.equal(
    await page.evaluate(() => requests.filter((x) => x.url.endsWith('/append')).length),
    2,
  );
  console.log(
    'PASS template dialog, server picker, upstream references, preview, AI handoff and revision guards',
  );
}
browserFixture(fixture, check).catch((err) => {
  console.error(err);
  process.exitCode = 1;
});
