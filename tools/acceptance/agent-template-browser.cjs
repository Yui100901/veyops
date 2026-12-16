// Render a real drawer and receipt. No application server, agent or remote host.
const assert = require('node:assert/strict');
const { browserFixture } = require('./web-fixture.cjs');

const fixture = `
  import {createRoot} from 'react-dom/client';
  import AgentDrawer from './pages/ai/AgentDrawer';
  import {askForTemplate} from './pages/ai/agent-template';
  import './styles.css';
  const project='11111111-1111-4111-a111-111111111111';
  const item='22222222-2222-4222-a222-222222222222';
  const receipt='33333333-3333-4333-a333-333333333333';
  Object.defineProperty(window,'sessionStorage',{value:{getItem:()=>'',setItem:()=>{},removeItem:()=>{}}});
  const sessions=[];
  const changes=[];
  const reply=data=>Response.json({data});
  const proposal={type:'PROJECT_GRAPH',projectId:project,definition:{
   startId:'in',templateAdvice:{canRepair:true,name:'历史部署',reason:'按需选择历史版本',parameters:{artifactInputs:[{artifactDefinitionId:item,source:'RUN_PARAMETER'}]}},
   artifactSlugs:{[item]:'backend'},
   canvas:{model:'FLOW_V2',nodes:[{id:'in',type:'START',name:'回滚后端',start:{}},{id:'out',type:'END',name:'结束'}],edges:[],endpoints:[{startId:'in',endId:'out'}]},
   requirements:[{kind:'HISTORY',label:'历史版本',scope:'部署入口',status:'SATISFIED',evidence:['in']},{kind:'SERVERS',label:'绑定服务器',scope:'主入口',status:'MISSING',detail:'尚未选定服务器'},{kind:'SCRIPT',status:'UNVERIFIED',detail:'命令未执行'}]
  }};
  window.changes=changes;
  window.prefill=()=>askForTemplate(project,'HISTORY_DEPLOY',{artifactInputs:[{artifactDefinitionId:item,source:'RUN_PARAMETER',credentials:'blocked'}],deployCommand:'blocked',password:'blocked'});
  window.fetch=async(url, options={})=>{
    if(options.method==='POST'){
      const body=JSON.parse(options.body);
      changes.push({url,body});
      if(url.endsWith('/conversations')) {
        sessions.push({...body,id:'session',effectiveMode:body.mode});
        return reply(sessions[0]);
      }
      return reply({});
    }
    if(url.endsWith('/conversations'))return reply(sessions);
    if(url.endsWith('/providers'))return reply([{configured:true,enabled:true}]);
    if(url.endsWith('/messages'))return reply([{id:receipt,role:'TOOL',content:JSON.stringify(proposal)}]);
    return reply([]);
  };
  createRoot(document.getElementById('root')).render(<AgentDrawer user={{id:'user',role:'ADMIN'}}/>);
`;

async function check(page) {
  await page.setViewportSize({ width: 390, height: 844 });
  const input = page.getByRole('textbox', { name: '发送给 AI 助手的消息' });
  await page.getByRole('button', { name: '展开 AI 助手' }).click();
  await input.waitFor();
  await page.evaluate(() => window.prefill());
  await page.waitForFunction(() =>
    document.querySelector('.agent-composer textarea')?.value.includes('HISTORY_DEPLOY'),
  );
  assert.doesNotMatch(await input.inputValue(), /blocked/);
  assert.deepEqual(await page.evaluate(() => window.changes), []);
  await page.getByRole('button', { name: '发送', exact: true }).click();
  await page.getByText('尚未选定服务器', { exact: true }).waitFor();
  const writes = await page.evaluate(() => window.changes);
  assert.equal(writes.length, 2);
  assert.equal(writes[0].body.mode, 'READ_ONLY');
  assert.equal(writes[0].body.resources[0].kind, 'PROJECT');
  await page.getByText(/明确要求 · 已满足 1\/2/).waitFor();
  await page
    .getByText(/命令未执行/)
    .first()
    .waitFor();
  await page.getByText('局部修改', { exact: true }).click();
  await page.getByLabel('修改草稿中的一项').selectOption({ label: '版本 · backend' });
  await page.getByRole('button', { name: '填写修改要求' }).click();
  assert.match(await input.inputValue(), /^基于草稿 33333333-.* 只改 artifactInputs 22222222-/);
  await input.fill('');
  await page.getByRole('button', { name: '追问并修复缺项' }).click();
  assert.match(await input.inputValue(), /绑定服务器/);
  assert.doesNotMatch(await input.inputValue(), /命令未执行/);
  assert.equal(await page.evaluate(() => window.changes.length), 2);
  assert(
    await page.locator('.agent-drawer').evaluate((el) => el.scrollWidth <= el.clientWidth + 1),
  );
  console.log(
    'PASS template to read-only draft, explicit checks, targeted edit and review without auto-apply',
  );
}
browserFixture(fixture, check).catch((e) => {
  console.error(e);
  process.exitCode = 1;
});
