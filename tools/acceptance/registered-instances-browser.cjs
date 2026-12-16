// Uses the same web-fixture.cjs harness as runtime-picker-browser.cjs. No remote calls.
const { readFile } = require('node:fs/promises');
const assert = require('node:assert/strict');
const { browserFixture } = require('./web-fixture.cjs');

const fixture = `
  import { createRoot } from 'react-dom/client';
  import ServiceMonitor from './pages/service-monitor/ServiceMonitor';
  import './styles.css';
  const loc = (id, type, selector) => ({id, type, selector, serverId:id,serverName:'主机 '+id,
    monitorEnabled:true, logsEnabled:true,alertsEnabled:false});
  const svc = {id:'service',name:'订单服务',projectId:'shop',projectName:'商店',revision:7,locations:[
    loc('A','DOCKER',{kind:'COMPOSE_SERVICE',project:'shop',service:'api'}),
    loc('B','SYSTEMD',{kind:'SYSTEMD_UNIT',unit:'foo.bar@blue.service'}),
  ]};
  const row=(id,name,locationId='A')=>({id,name,type:locationId==='B'?'SYSTEMD':'DOCKER',active:true,
    status:'RUNNING',detail:'运行中',image:'shop:v3', associations:[{monitorId:svc.id,monitorRevision:7,
    projectId:'shop',projectName:'商店',locationId,binding:id}]});
  const reply = data => Response.json({data});
  const unit = 'foo.bar@blue.service';
  let record, receipt, recreated=false;
  window.rebuilds=[];
  Object.defineProperty(navigator,'clipboard',{value:{writeText:async text=>{window.copied=text}}});
  window.actions = [];
  window.requests = [];
  window.fetch = async (url, options) => {
    const path=url.replace('/api/v1','');
    window.requests.push(path);
    if (path==='/service-monitors/service') return reply(svc);
    if (path==='/service-monitors') return reply({items:[svc]});
    if (path==='/servers/A/runtime-services?type=DOCKER') return reply({
      items:[{...row('a'.repeat(64),'shop-api-1'),composeProject:'shop'},row((recreated?'e':'b').repeat(64),'shop-api-2'),
        row('c'.repeat(64),'different-service','C'),{...row('d'.repeat(64),'candidate'),associations:[{candidate:true}]}],errors:[],observedAt:1000});
    if (path==='/servers/B/runtime-services?type=SYSTEMD') return reply({
      items:[row(unit,unit,'B')],errors:[],observedAt:1000});
    if(path==='/servers/A/container-recreations/preview'){
      const body=JSON.parse(options.body);
      window.rebuilds.push([path,body]);
      receipt={id:'operation',status:'PREVIEW',message:'',summary:{locationId:'A',binding:body.binding,
        originalId:body.containerId, originalImage:'sha256:pinned',targetImage:'sha256:pinned',name:'shop-api-2',
        wasRunning:true,ports:['18080 → 8080/tcp'],mounts:[{name:'shop-data',target:'/data',writable:true}],
        networks:['shop-network'],restartPolicy:{Name:'on-failure',MaximumRetryCount:3},tagWarning:'标签已变化，使用原镜像 ID'}};
      return reply(receipt);
    }
    if(path==='/servers/A/container-recreations/operation/execute'){
      window.rebuilds.push([path,JSON.parse(options.body)]);
      recreated=true;
      receipt={...receipt,status:'SUCCEEDED',candidateId:'e'.repeat(64),backupName:'retained',message:'RUNNING'};
      if(window.rebuilds.length===3)throw new Error('lost acknowledgement');
      return reply(receipt);
    }
    if(path==='/servers/A/container-recreations?locationId=A')return reply([receipt]);
    if (path.includes('/runtime-services/container-config?')) {
      const expected='b'.repeat(64);
      if (path!=='/servers/A/runtime-services/container-config?ids='+expected+'&binding='+expected)
        return Response.json({error:{message:'原容器不可访问'}},{status:403});
      return reply({configs:[{id:expected,config:{imageId:'sha256:'+'a'.repeat(64)}}],
        errors:[],notes:[],run:"docker run '<需补填>'",compose:"services:\\n  app: {}\\n"});
    }
    if (path.includes('/runtime-services/logs?')) return reply({lines:['选中副本的日志'],cursor:'x',observedAt:1000});
    if (path.endsWith('/actions') && options.method==='POST') {
      const data=JSON.parse(options.body);
      window.actions.push([path,data]);
      record={id:data.requestId,type:data.type,instance_id:data.id,name:'shop-api-2',created_at:1000,status:'SUCCEEDED',action:data.action};
      if (window.actions.length===1) throw new Error('lost acknowledgement');
      return reply(record);
    }
    if (path.includes('/actions/')) return reply(record);
    if (path.endsWith('/actions?locationId=A') && record) return reply([record]);
    return reply([]);
  };
  const root=createRoot(document.getElementById('root'));
  window.openRole=(role='OPERATOR')=>{
    const [path,query]=location.hash.slice(1).split('?');
    root.render(<ServiceMonitor path={path || '/service-management'} query={new URLSearchParams(query)} user={{role}} />);
  };
  window.onhashchange=()=>openRole();
  openRole();
`;

async function check(page) {
  const rows = page.locator('.runtime-list > li');
  const button = (parent, name) => parent.getByRole('button', { name, exact: true });
  await page.locator('.monitor-list').getByText('实例管理').click();
  await page.getByLabel('部署位置').waitFor();
  assert.equal(await rows.count(), 0);
  await page.getByLabel('部署位置').selectOption('A');
  const second = rows.filter({ hasText: 'shop-api-2' });
  await second.waitFor();
  assert.equal(await rows.count(), 2);
  for (const width of [390, 1280, 1440]) {
    await page.setViewportSize({ width, height: 920 });
    assert(
      await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth),
      'instance list exceeds viewport at ' + width,
    );
  }
  await button(second, '查看日志').click();
  const dialog = page.getByRole('dialog');
  await dialog.getByText('选中副本的日志').waitFor();
  const requests = await page.evaluate(() => window.requests);
  const url = new URL(
    requests.find((path) => path.includes('/runtime-services/logs?')),
    'https://example.test',
  );
  assert.equal(url.pathname, '/servers/A/runtime-services/logs');
  assert.equal(url.searchParams.get('id'), 'b'.repeat(64));
  assert.equal(url.searchParams.get('binding'), 'b'.repeat(64));
  assert.match(
    await dialog.getByText('查看该实例的采集历史').getAttribute('href'),
    /locationId=A&instance=b{64}$/,
  );
  await page.keyboard.press('Escape');
  await button(second, '还原运行命令').click();
  await dialog.getByText('主机 A · shop-api-2').waitFor();
  const output = dialog.getByLabel('配置文本');
  assert.match(await output.inputValue(), /^docker run/);
  for (const type of ['run', 'compose']) {
    await dialog.getByLabel('查看方式').selectOption(type);
    const value = await output.inputValue();
    await button(dialog, '复制').click();
    assert.equal(await page.evaluate(() => window.copied), value);
    const event = page.waitForEvent('download');
    await button(dialog, '下载').click();
    const file = await event;
    assert.equal(file.suggestedFilename(), type === 'run' ? 'docker-run.txt' : 'compose.yaml');
    assert.equal(await readFile(await file.path(), 'utf8'), value);
  }
  await page.keyboard.press('Escape');
  await button(rows.nth(0), '还原运行命令').click();
  await dialog.getByText('原容器不可访问').waitFor();
  assert.equal(await output.count(), 0);
  await page.keyboard.press('Escape');
  await button(second, '重启').click();
  await dialog.getByText(/订单服务.*主机 A.*shop-api-2/).waitFor();
  await button(dialog, '重启').click();
  await button(dialog, '重试原请求').click();
  await page.getByText('shop-api-2 · 重启 · 命令成功').waitFor();
  const actions = await page.evaluate(() => window.actions);
  assert.equal(actions.length, 2);
  assert.deepEqual(actions[0], actions[1]);
  assert.equal(actions[0][0], '/servers/A/runtime-services/actions');
  assert.equal(actions[0][1].id, 'b'.repeat(64));
  assert.equal(actions[0][1].binding, 'b'.repeat(64));
  assert.equal(await button(rows.nth(0), '按原配置重建').count(), 0);
  for (const cancel of [true, false]) {
    await button(second, '按原配置重建').click();
    await button(dialog, '预览重建').click();
    await dialog.getByText('标签已变化，使用原镜像 ID').waitFor();
    for (const value of ['18080', 'shop-network', 'shop-data', 'on-failure', '可写层']) {
      assert((await dialog.innerText()).includes(value));
    }
    if (cancel) {
      await button(dialog, '取消预览').click();
      assert.deepEqual(await page.evaluate(() => window.rebuilds), [
        [
          '/servers/A/container-recreations/preview',
          { containerId: 'b'.repeat(64), binding: 'b'.repeat(64) },
        ],
      ]);
      continue;
    }
    await button(dialog, '确认重建').click();
    await dialog.getByText(/如已发送确认/).waitFor();
    await button(dialog, '确认重建').click();
    await dialog.getByText('重建成功').waitFor();
    await page.keyboard.press('Escape');
  }
  const rebuilds = await page.evaluate(() => window.rebuilds);
  assert.equal(rebuilds.length, 4);
  assert.deepEqual(rebuilds[2], rebuilds[3]);
  await second.getByText('e'.repeat(12)).waitFor();
  await button(page, '容器重建记录').click();
  await dialog.getByText(/shop-api-2.*重建成功/).click();
  await dialog.getByText('e'.repeat(64)).waitFor();
  await page.keyboard.press('Escape');
  await button(second, '查看日志').click();
  await dialog.getByText('选中副本的日志').waitFor();
  assert(
    (await page.evaluate(() => window.requests)).some((path) =>
      path.startsWith('/servers/A/runtime-services/logs?type=DOCKER&id=' + 'e'.repeat(64)),
    ),
  );
  await page.keyboard.press('Escape');
  await page.getByLabel('部署位置').selectOption('B');
  const unit = rows.filter({ hasText: 'foo.bar@blue.service' });
  await unit.waitFor();
  assert.equal(await rows.count(), 1);
  assert.equal(await button(unit, '还原运行命令').count(), 0);
  assert.equal(await button(unit, '按原配置重建').count(), 0);
  assert.equal(await button(unit, '停止').count(), 1);
  await page.evaluate(() => window.openRole('VIEWER'));
  await button(unit, '停止').waitFor({ state: 'detached' });
  assert.equal(await button(unit, '重启').count(), 0);
  await button(unit, '查看日志').click();
  await dialog.getByText('选中副本的日志').waitFor();
  assert(
    (await page.evaluate(() => window.requests)).some((path) =>
      path.startsWith('/servers/B/runtime-services/logs?type=SYSTEMD&id=foo.bar%40blue.service'),
    ),
  );
  console.log(
    'PASS registered services: precise location, replica, unit, logs, matching export/copy/download, rebuild preview/retry/rebinding, idempotent retry and viewer controls',
  );
}

browserFixture(fixture, check).catch((error) => {
  console.error(error);
  process.exitCode = 1;
});
