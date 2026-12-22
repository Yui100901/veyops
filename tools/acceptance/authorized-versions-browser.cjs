const assert = require('node:assert/strict');
const { browserFixture } = require('./web-fixture.cjs');
const fixture = `
 import {createRoot} from 'react-dom/client';
 import AccessWorkspace from './pages/access/AccessWorkspace';
 import {EnvironmentManager} from './pages/access/ResourcePermissions';
 import './styles.css';
 import './pages/access/access.css';
 const root=createRoot(document.getElementById('root'));
 const env={id:'prod',name:'生产',protected:true,projectId:'project',flowIds:['ship'],serverIds:['a','b'],revision:'environment'};
 const project={id:'project',name:'test',flows:[{id:'ship',name:'交付',version:9,deployOnly:true,artifactInputs:[{name:'站点',parameterId:'artifact:VERSION',definitionId:'site',required:true}]},{id:'build',name:'构建',version:9}]};
 const catalog={projects:[project],servers:[{id:'a',name:'节点一'},{id:'b',name:'节点二'}],environments:[env],runs:[]};
 const reply=data=>Response.json({data});
 window.requests=[]; window.readonly=false;
 window.fetch=async(url,init={})=>{
  const body=init.body&&JSON.parse(init.body);
  window.requests.push({url,body});
  if(url.endsWith('/access/catalog'))return reply(catalog);
  if(url.endsWith('/access/workspace'))return reply({...catalog,scope:{restricted:true,runEnvironmentIds:window.readonly?[]:['prod'],commandServerIds:[]}});
  if(url.includes('/access/artifact-sources/'))return reply(body??{rules:[],revision:'old',environmentRevision:'environment',version:9,inputs:[{flowId:'ship',definitionId:'site'}],definitions:[{id:'site',name:'站点'}]});
  if(url.includes('/access/artifacts?')){
   const item={id:'one',name:'站点',flowName:'构建',runNumber:31,version:8,createdAt:1700000000000,commitSha:'c'.repeat(40),digest:'9'.repeat(64),verification:'AVAILABLE',verified:true,reason:window.readonly?'仅授权查看版本信息':undefined};
   return reply({items:[item,{...item,id:'two',runNumber:32,verification:'MISSING',verified:false,reason:'实物缺失，请复核'}]});
  }
  if(url.endsWith('/access/preview'))return reply({steps:['分发'],protected:true,configurationHash:'hash',artifactIds:['one']});
  if(url.endsWith('/access/approvals')&&body)return reply({id:'request'});
  if(url.endsWith('/access/approvals'))return reply({items:[
   {id:'blocked',requesterId:'member',requesterName:'发布人',status:'BLOCKED',steps:[],blockedReason:'请联系管理员。',canWithdraw:true},
   {id:'handled',requesterId:'other',requesterName:'其他成员',status:'REJECTED',steps:[],handledByMe:true,comment:'已核实旧版本'},
   {id:'failed',requesterId:'member',requesterName:'发布人',environmentId:'prod',environmentName:'生产',projectName:'test',flowId:'ship',flowName:'交付',serverId:'b',serverName:'节点二',version:9,createdAt:1700000000000,status:'EXECUTED',steps:[],result:{status:'FAILED',applied:true,current:true,verification:'FAILED',previousVerified:'prior',recoverable:true}}]});
  return reply({items:[]});
 };
 window.render=mode=>{
   window.readonly=mode==='VIEWER';
   root.render(mode==='ADMIN'?<EnvironmentManager/>:<AccessWorkspace key={mode} user={{id:'member',restricted:true,role:mode}}/>);
 };
 window.render('ADMIN');
`;
async function check(page) {
  const button = (name) => page.getByRole('button', { name, exact: true });
  await button('产物来源').click();
  await button('添加来源').click();
  assert.equal(await button('保存').isDisabled(), true);
  await page.getByLabel('来源构建入口').selectOption('build');
  await page.getByRole('checkbox', { name: /允许交付/ }).check();
  await button('保存').click();
  assert.deepEqual(await page.evaluate(() => requests.find((r) => r.body?.rules)?.body), {
    version: 9,
    environmentRevision: 'environment',
    revision: 'old',
    rules: [{ flowId: 'ship', definitionId: 'site', sourceFlowId: 'build', deliver: true }],
  });
  await page.evaluate(() => render('OPERATOR'));
  await button('选择入口').click();
  const server = page.getByLabel('执行服务器');
  await server.selectOption('a');
  const preview = button('预览执行计划');
  const select = page.getByLabel('交付版本', { exact: true });
  await select.locator('option[value="one"]').waitFor({ state: 'attached' });
  assert.equal(await preview.isDisabled(), true);
  assert.equal(await select.locator('option[value="two"]').count(), 0);
  await page.getByLabel('版本筛选').selectOption('VERIFIED');
  await page.getByRole('searchbox', { name: '查找运行、提交或摘要' }).fill('31');
  await page.getByRole('dialog').getByRole('button', { name: '查找', exact: true }).click();
  await select.selectOption('one');
  await page.getByText('9'.repeat(64), { exact: true }).first().waitFor();
  assert.ok(
    await page.evaluate(() =>
      requests.some((r) => r.url.includes('filter=VERIFIED') && r.url.includes('q=31')),
    ),
  );
  await server.selectOption('b');
  assert.equal(await preview.isDisabled(), true);
  await select.selectOption('one');
  await preview.click();
  await page.getByRole('textbox', { name: /变更说明/ }).fill('恢复已验证版本');
  await button('提交审批').click();
  await page.getByText(/已提交发布申请 request/).waitFor();
  const body = await page.evaluate(() => requests.find((r) => r.body?.reason).body);
  assert.equal(body.serverId, 'b');
  assert.deepEqual(body.inputs.parameters, { 'artifact:VERSION': 'one' });
  assert.equal(body.expectedConfigurationHash, 'hash');
  await page.getByText('业务验证失败', { exact: true }).waitFor();
  assert.equal(await page.getByText('已完成回滚').count(), 0);
  await button('待我审批 · 0').waitFor();
  await page.getByRole('row').filter({ hasText: '暂无可用审批人' }).getByRole('button').click();
  await page.getByText(/请联系管理员。可撤回申请/).waitFor();
  await button('撤回申请').waitFor();
  await button('返回').click();
  await button('我已处理 · 1').click();
  await button('查看详情').click();
  await page.getByText('已核实旧版本').waitFor();
  for (const name of ['通过审批', '驳回', '确认执行', '撤回申请']) {
    assert.equal(await button(name).count(), 0);
  }
  await button('返回').click();
  await button('我的申请 · 2').click();
  await button('预览回滚').click();
  await page.getByText(/回滚预览仅列出/).waitFor();
  assert.equal(await server.inputValue(), 'b');
  assert.equal(await server.isDisabled(), true);
  assert.equal(await page.getByLabel('版本筛选').inputValue(), 'VERIFIED');
  assert.equal(await preview.isDisabled(), true);
  await select.selectOption('one');
  await preview.click();
  assert.equal(await button('提交审批').isDisabled(), true);
  assert.equal(await page.evaluate(() => requests.filter((r) => r.body?.reason).length), 1);
  await page.evaluate(() => render('VIEWER'));
  await button('查看版本').click();
  await server.selectOption('a');
  await page.getByText('仅授权查看版本信息').waitFor();
  assert.equal(await select.count(), 0);
  assert.equal(await preview.count(), 0);
}
browserFixture(fixture, check).then(() => console.log('Authorized version picker OK'));
