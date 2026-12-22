const assert = require('node:assert/strict');
const { browserFixture } = require('./web-fixture.cjs');
const fixture = `
 import {createRoot} from 'react-dom/client';
 import AccessWorkspace from './pages/access/AccessWorkspace';
 import {ProjectHistory} from './pages/access/TeamHistory';
 import {refreshResourceLists} from './api';
 import './styles.css';
 import './pages/access/access.css';
 const root=createRoot(document.getElementById('root'));
 const reply=data=>Response.json({data});
 const env={id:'qa',name:'测试',projectId:'project',flowIds:['ship'],serverIds:['a'],revision:'1'};
 const project={id:'project',name:'测试站点',flows:[{id:'ship',name:'交付',version:9}]};
 const catalog={projects:[project],servers:[{id:'a',name:'节点一'}],environments:[env],runs:[],scope:{restricted:true,historyEnvironmentIds:['qa'],runEnvironmentIds:[],commandServerIds:[]}};
 const failure={nodeId:'probe',type:'CHECK',name:'订单检查',status:'FAILED',summary:'检查未通过，请核对业务响应和退出状态。'};
 const row={id:'run',projectId:'project',projectName:'测试站点',environmentId:'qa',environmentName:'测试',serverId:'a',serverName:'节点一',flowName:'交付',flowId:'ship',runNumber:32,status:'FAILED',createdAt:1700000000000,durationMs:8000,triggerType:'WEBHOOK',username:'publisher',version:9,deliveryId:'hook-32',sources:[{commitSha:'a'.repeat(40),ref:'refs/heads/main'},{commitSha:'c'.repeat(40),ref:'refs/heads/release/one',triggered:true}],failure,approvalId:'approval-32',deployment:{status:'FAILED',verification:'FAILED',applied:true,current:true,previousVerified:'previous',recoverable:true},artifacts:[{name:'站点',id:'original',fingerprint:'f'.repeat(64),input:true}]};
 window.requests=[];
 window.fetch=async(url,init={})=>{
  window.requests.push([url,init.method??'GET']);
  if(url.endsWith('/access/workspace'))return reply(catalog);
  if(url.endsWith('/access/history/run')){
   if(window.empty)return Response.json({message:'无权查看'},{status:404});
   return reply({...row,nodes:[failure]});
  }
  if(url.includes('/access/history?')){
   if(window.empty)return reply({items:[]});
   if(url.includes('cursor='))return reply({items:[{...row,id:'prior',runNumber:31,deliveryId:'hook-31',status:'SUCCESS',failure:undefined,deployment:{status:'SUCCESS',latestVerified:true,applied:true,verification:'PASSED'}}]});
   return reply({items:[row],nextCursor:'next'});
  }
  return reply({items:[]});
 };
 window.start=(who)=>{
   window.empty=who==='none';
   root.render(who==='project'?<ProjectHistory id="project" name="测试站点" onClose={()=>{}}/>:<AccessWorkspace key={who} user={{id:who,restricted:true,role:'VIEWER'}}/>);
 };
 window.revoke=()=>{window.empty=true;refreshResourceLists('/access/history','/access/history/run')};
`;
async function check(allowed, isolatedPage) {
  const denied = await isolatedPage();
  await denied.evaluate(() => start('none'));
  await allowed.evaluate(() => start('handover'));
  await denied.getByText('暂无匹配的运行记录。').waitFor();
  assert.equal(await denied.getByText(/hook-32/).count(), 0);
  const btn = (page, name) => page.getByRole('button', { name, exact: true });
  await allowed.getByText('业务验证失败').waitFor();
  await allowed.getByText('触发来源 · refs/heads/release/one').waitFor();
  assert.equal(await allowed.getByText('触发来源 · refs/heads/main').count(), 0);
  await allowed.getByLabel('项目', { exact: true }).selectOption('project');
  await allowed.getByLabel('发布环境', { exact: true }).selectOption('qa');
  await allowed.getByLabel('入口', { exact: true }).selectOption('ship');
  await allowed.getByLabel('目标', { exact: true }).selectOption('a');
  await allowed.getByLabel('结果', { exact: true }).selectOption('FAILED');
  await allowed.getByRole('searchbox').fill('hook-32');
  await btn(allowed, '查找').click();
  await btn(allowed, '下一页').click();
  await allowed.getByText('业务验证通过').waitFor();
  await btn(allowed, '上一页').click();
  await btn(allowed, '查看运行').click();
  const detail = allowed.getByRole('dialog', { name: '运行详情' });
  await detail.getByText(/审批单 · approval-32/).waitFor();
  await detail
    .getByText(/订单检查/)
    .last()
    .waitFor();
  await detail.getByText(/实物指纹/).waitFor();
  assert.equal(await btn(allowed, '预览回滚').count(), 0);
  assert.equal(await btn(allowed, '选择入口').count(), 0);
  const traffic = await allowed.evaluate(() => window.requests);
  assert.ok(
    traffic.some(
      ([url]) =>
        url.includes('projectId=project') &&
        url.includes('flowId=ship') &&
        url.includes('serverId=a') &&
        url.includes('filter=FAILED') &&
        url.includes('q=hook-32'),
    ),
  );
  assert.ok(traffic.every(([url, method]) => method === 'GET' && !url.includes('logs')));
  await allowed.evaluate(() => revoke());
  await allowed.getByText('暂无匹配的运行记录。').waitFor();
  await detail
    .getByText(/订单检查/)
    .first()
    .waitFor({ state: 'detached' });
  await denied.evaluate(() => start('project'));
  await denied.getByText('业务验证失败').waitFor();
  assert.ok(
    await denied.evaluate(() => requests.some(([url]) => url.includes('projectId=project'))),
  );
}
browserFixture(fixture, check).then(() => console.log('Team history and isolated sessions OK'));
