const assert = require('node:assert/strict');
const { browserFixture } = require('./web-fixture.cjs');
const fixture = `
import {createRoot} from 'react-dom/client';
import {ProjectRepositoryEditor} from './pages/projects/repositories/ProjectRepositoryEditor';
import {simplifiedSourceDirectory} from './pages/execution-graph/simplified-flow';
import './styles.css';
window.directory = simplifiedSourceDirectory;
window.fetch=async(url,opts)=>{
  const body=opts?.body?JSON.parse(opts.body):null
  const ssh={id:'only',name:'部署密钥',status:'ACTIVE',type:'GIT_SSH_KEY'}
  let data
  if(url.endsWith('/servers')) data=[{id:'pinned',name:'测试机',host:'test',hostKeyFingerprint:'verified'},{id:'unknown',name:'未确认'}]
  else if(url.endsWith('/credentials') && body){window.created=body;data=ssh}
  else if(url.endsWith('/credentials')) data=[...(window.created?[ssh]:[]),{id:'http',name:'HTTP',type:'GIT_PASSWORD',status:'ACTIVE'},{id:'login',name:'登录',type:'SSH_KEY',status:'ACTIVE'}]
  else data=body
  return new Response(JSON.stringify({data}),{headers:{'Content-Type':'application/json'}})
};
createRoot(document.getElementById('root')).render(<ProjectRepositoryEditor role="ADMIN" projectId="project" initialUrl="https://forge.example/team/App.git" onSaved={v=>window.saved=v} onClose={()=>{}}/>)
`;
async function check(page) {
  const url = page.locator('[name=cloneUrl]'),
    id = page.locator('[name=credentialId]');
  await page.locator('[name=name]').fill('App');
  await id.selectOption('http');
  const ssh = 'git@forge.example:team/App.git';
  await url.fill(ssh);
  assert.equal(await id.inputValue(), '');
  assert.equal(await id.locator('option').count(), 1);
  assert.equal(await page.evaluate((s) => window.directory(s), ssh), 'App');
  assert.equal(
    await page.evaluate(() => window.directory('ssh://git@forge.example:2222/team/App.git')),
    'App',
  );
  await page.getByRole('button', { name: '新建凭据' }).click();
  await page.locator('[name=sshUrl]').fill(ssh);
  await page.locator('[name=hookUrl]').fill('https://forge.example/team/App.git');
  await page.locator('[name=hostKey]').fill('ssh-ed25519 DEMO');
  await page.locator('[name=serverIds]').selectOption('pinned');
  assert.equal(await page.locator('[name=serverIds] option').count(), 1);
  await page.locator('[name=secret]').fill('demo');
  await page.locator('[name=name]').last().fill('部署密钥');
  await page.getByRole('button', { name: '加密并保存' }).click();
  await page.waitForFunction(() => window.created);
  const data = await page.evaluate(() => window.created);
  assert.equal(data.type, 'GIT_SSH_KEY');
  assert.equal(data.secret.serverIds, 'pinned');
  assert.equal(data.secret.sshUrl, ssh);
  assert.equal(data.secret.privateKey, 'demo');
  await page.getByRole('button', { name: '添加仓库', exact: true }).click();
  await page.waitForFunction(() => window.saved);
  const saved = await page.evaluate(() => window.saved);
  assert.equal(saved.credentialId, 'only');
  assert.equal(saved.cloneUrl, ssh);
  assert.ok(!JSON.stringify(saved).includes('demo'));
}
browserFixture(fixture, check).then(() =>
  console.log('Git SSH creation, host selection and repository binding OK'),
);
