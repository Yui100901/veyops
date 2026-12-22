const assert = require('node:assert/strict');
const { browserFixture } = require('./web-fixture.cjs');

const fixture = `
 import {createRoot} from 'react-dom/client';
 import { NotificationPage,NotificationPreferencesPage, NotificationBell } from './pages/notifications/Notifications';
 import {refreshResourceLists} from './api';
 import './styles.css';
 import './pages/access/access.css';
 const root=createRoot(document.getElementById('root'));
 const reply=(data)=>Response.json({data});
 const catalog={projects:[{id:'p',name:'示例',flows:[{id:'test',name:'测试入口'}]}],subscriptions:[]};
 let read=false,revoked=false;
 const notice={id:'n',stage:'FLOW',title:'测试入口 · 构建失败',message:'Build · 投递 demo-22',projectName:'示例',projectId:'p',href:'#/notifications?run=run-22',runs:[{id:'run-22',name:'测试机',status:'构建失败'}],level:'FAILURE',createdAt:1700000000000};
 const failure={nodeId:'build',name:'执行构建',type:'BUILD',status:'FAILED',summary:'请核对工具链和构建输入。'};
 const detail={id:'run-22',projectName:'示例',serverName:'测试机',flowName:'测试入口',status:'FAILED',triggerType:'WEBHOOK',version:2,deliveryId:'demo-22',createdAt:1700000000000,nodes:[failure],failure};
 window.traffic=[];
 window.fetch=async(url,init={})=>{
  const path=url.replace(/^.*?\\/api\\/v1/,'');
  window.traffic.push([path,init.method||'GET']);
  if(path==='/notifications/flows'){
    if(init.method==='PUT')catalog.subscriptions=JSON.parse(init.body).subscriptions;
    return reply(revoked?{projects:[],subscriptions:[]}:catalog)
  }
  if(path==='/notifications/unread-count')return reply({unreadCount:read||revoked?0:1});
  if(path==='/notifications/n/read'){read=true;return reply({ok:true})}
  if(path==='/notifications')return reply({unreadCount:read||revoked?0:1,items:revoked?[]:[{...notice,readAt:read?1:null}]});
  if(path==='/access/history/run-22')return revoked?Response.json({error:{message:'无权查看'}},{status:404}):reply(detail);
  return Response.json({error:{message:"unexpected"}},{status:403})
 };
 window.subs=()=>catalog.subscriptions;
 window.settings=()=>root.render(<NotificationPreferencesPage restricted/>);
 window.show=(id)=>root.render(<><NotificationBell active/><NotificationPage restricted runId={id}/></>);
 window.revoke=()=>{revoked=true;refreshResourceLists('/notifications','/notifications/unread-count','/access/history/run-22','/notifications/flows')};
`;
async function check(page, isolated) {
  const denied = await isolated();
  await denied.evaluate(() => {
    revoke();
    show('run-22');
  });
  await denied.getByText('无权查看').waitFor();
  assert.equal(await denied.getByText(/demo-22/).count(), 0);
  await page.evaluate(() => settings());
  const button = (label) => page.getByRole('button', { name: label, exact: true });
  await page.getByLabel('订阅项目').selectOption('p');
  await page.getByLabel('执行链入口').selectOption('test');
  await button('添加订阅').click();
  await page.getByText('已保存执行链订阅。').waitFor();
  assert.deepEqual(await page.evaluate(() => subs()), [
    { projectId: 'p', flowId: 'test', mode: 'RECOVERY' },
  ]);
  await page.getByLabel('提醒方式').selectOption('ALL');
  await button('更新订阅').click();
  await page.waitForFunction(() => subs()[0].mode === 'ALL');
  await button('取消订阅').click();
  await page.getByText('已取消该项订阅。').waitFor();
  await page.evaluate(() => show());
  await page.getByText('测试入口 · 构建失败').waitFor();
  const link = page.getByRole('link', { name: '测试机 · 构建失败' });
  assert.equal(await link.getAttribute('href'), '#/notifications?run=run-22');
  await page.getByLabel('通知，1 条未读').waitFor();
  await button('标为已读').click();
  await page.getByText('没有未读通知').waitFor();
  await page.evaluate(() => show('run-22'));
  const detail = page.getByRole('dialog', { name: '运行详情' });
  await detail.getByText('投递 · demo-22').waitFor();
  await detail.getByText('请核对工具链和构建输入。').last().waitFor();
  await page.setViewportSize({ width: 375, height: 740 });
  assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth));
  await page.evaluate(() => revoke());
  await detail.getByText('无权查看').waitFor();
  await page.getByText('暂无匹配的通知').waitFor();
  assert.equal(await page.getByText(/demo-22/).count(), 0);
  const traffic = await page.evaluate(() => window.traffic);
  assert.ok(
    traffic.every(([path]) =>
      [
        '/notifications/flows',
        '/notifications/unread-count',
        '/notifications/n/read',
        '/notifications',
        '/access/history/run-22',
      ].includes(path),
    ),
    JSON.stringify(traffic),
  );
}
browserFixture(fixture, check).then(() =>
  console.log('Flow notice subscriptions, results and revocation OK'),
);
