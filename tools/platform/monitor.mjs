import assert from 'node:assert/strict';
import { randomUUID } from 'node:crypto';
import { account, withSSHServer } from '../node-management/fixtures.cjs';
import { withNodeSession } from '../node-management/host.cjs';
import { eventually, fixture } from './fixture.cjs';
import { record as saveProof } from './scenarios/fixture.cjs';

const reduced = 'core,access,resources,nodes,credentials,servers,monitor,logs,notifications';
const unit = 'room-light.service';
const name = '会议室灯光服务';
const checkViewer = async ({ page, context }, monitor, server) => {
  try {
    await page.goto('/#/service-management/' + monitor + '?panel=instances');
    await page.getByText(unit, { exact: true }).first().waitFor();
    assert.equal(
      await page.getByRole('button', { name: /重启|停止|执行命令|重建|手动检查/ }).count(),
      0,
    );
    for (const path of [
      'commands/execute',
      'servers/' + server + '/runtime-services/actions',
      'projects/' + randomUUID() + '/execution-graph/flows/release/run',
      'service-monitors/' + monitor + '/refresh',
    ]) {
      const r = await context.request.post('/api/v1/' + path, { data: {} });
      assert.ok([403, 404, 405].includes(r.status()), path + ' returned ' + r.status());
    }
    const notices = await context.request.get('/api/v1/notifications');
    assert.ok((await notices.json()).data.items.some((n) => n.stage === 'SERVICE_MONITOR'));
  } finally {
    await context.close();
  }
};

async function verify(driver, preset) {
  const full = preset === 'full';
  const proof = { driver, preset, scenario: 'monitor', roles: ['ADMIN', 'VIEWER'] };
  await fixture(driver, async ({ bin, env, sql, serve }) => {
    let running = true,
      monitor,
      host,
      linked,
      project,
      location,
      checked;
    const history = [];
    function record(message) {
      history.push({
        __CURSOR: 's=test;i=' + history.length,
        __REALTIME_TIMESTAMP: String(Date.now() * 1000),
        MESSAGE: message,
      });
    }
    function respond(cmd) {
      if (cmd.includes('systemctl list-units'))
        return (
          unit +
          ' loaded ' +
          (running ? 'active running' : 'inactive dead') +
          ' room light\nVEYOPS_UNIT_FILES\n' +
          unit +
          ' enabled\n'
        );
      if (cmd.includes('systemctl show --property=LoadState --value')) return 'loaded\n';
      if (cmd.includes('systemctl show --property=LoadState,ActiveState'))
        return (
          'LoadState=loaded\nActiveState=' +
          (running ? 'active' : 'inactive') +
          '\nSubState=' +
          (running ? 'running' : 'dead') +
          '\nNRestarts=0\nInvocationID=abc001\n'
        );
      if (cmd.includes('journalctl'))
        return history
          .filter(
            (_, i) =>
              !cmd.includes('--after-cursor=') || i > Number(/s=test;i=(\d+)/.exec(cmd)?.[1]),
          )
          .map((line) => JSON.stringify(line) + '\n')
          .join('');
      return 'Linux\nVEYOPS_OS=Linux\n';
    }
    await withSSHServer(
      '只读系统服务',
      async (ssh) => {
        record('room-light initial snapshot');
        const selection = { VEYOPS_MODULES: '', VEYOPS_PRESET: preset, VEYOPS_MODULE_FILE: '' };
        await withNodeSession(bin, { ...env, ...selection }, async (ctx) => {
          const { page, post, get, fit, snap } = ctx;
          const requests = [],
            errors = [];
          page.on('request', (r) => requests.push(new URL(r.url()).pathname));
          page.on('response', (r) => {
            if (r.status() >= 400 && r.url().includes('/api/v1/'))
              errors.push([r.status(), new URL(r.url()).pathname]);
          });
          const caps = await get('modules');
          for (const t of ['SampleServices', 'CollectDueServiceLogs', 'ExtractLogs'])
            assert.ok(caps.timers.includes(t), t);
          proof.modules = [...caps.enabled].sort();
          if (full) {
            assert.ok(
              ['monitor', 'projects', 'delivery', 'flows'].every((m) => caps.enabled.includes(m)),
            );
          } else {
            assert.deepEqual(proof.modules, reduced.split(',').sort());
            assert.ok(!caps.timers.some((t) => /Graph|Address|Discover|External|Flow/.test(t)));
          }
          const credential = await post('credentials', ssh.credentialInput);
          host = (
            await post('servers', {
              name: '会议室主机',
              host: '127.0.0.1',
              port: ssh.port,
              username: 'readonly',
              credentialId: credential.id,
              hostKeyFingerprint: ssh.fingerprint,
            })
          ).id;
          await page.goto('/#/service-management/new?serverId=' + host + '&type=SYSTEMD');
          await page
            .getByRole('region', { name: '选择已有实例' })
            .getByRole('button', { name: /room-light.service/ })
            .click();
          if (!full) assert.equal(await page.getByText('关联项目（可选）').count(), 0);
          await page.getByLabel('服务名称').fill(name);
          await page.getByLabel('异常告警').check();
          await page.getByLabel('采集日志').check();
          const saved = page.waitForResponse(
            (r) => r.url().endsWith('/service-monitors') && r.request().method() === 'POST',
          );
          await page.getByRole('button', { name: '保存', exact: true }).click();
          const response = await saved;
          assert.equal(response.status(), 201);
          const row = (await response.json()).data;
          monitor = row.id;
          location = row.locations[0].id;
          assert.ok(!row.projectId && !row.serviceId);
          const base = 'service-monitors/' + monitor;
          const observe = async (status) => {
            const loc = (await get(base)).locations[0];
            return loc.observation?.status === status && loc.observation;
          };
          await eventually(() => observe('RUNNING'), 18000);
          await eventually(
            async () =>
              JSON.stringify(await get(base + '/logs/entries')).includes(
                'room-light initial snapshot',
              ),
            22000,
          );
          const viewer = await account(ctx, 'observing', 'VIEWER');
          const refresh = async (status) => {
            running = status === 'RUNNING';
            record('room-light ' + status);
            await post(base + '/refresh', {});
            assert.ok(await observe(status));
          };
          await refresh('STOPPED');
          const stopped = (await get(base + '/events')).items.find((e) => e.status === 'STOPPED');
          assert.ok(stopped);
          await page.goto(
            '/#/service-management/' +
              monitor +
              '?locationId=' +
              location +
              '&eventId=' +
              stopped.id,
          );
          await page.getByText(unit, { exact: false }).first().waitFor();
          await page.goto('/#/notifications');
          await page.getByText(new RegExp(name)).first().waitFor();
          await snap(driver + '-' + preset + '-notice');
          await refresh('RUNNING');
          const recovered = (await get(base + '/events')).items.find((e) => e.kind === 'RECOVERED');
          assert.ok(recovered?.id && stopped.id);
          const audit = await sql(
            'select id from audit_logs where resource_id=? and action=?',
            monitor,
            'service_monitor.create',
          );
          assert.equal(audit.length, 1);
          Object.assign(proof, {
            server: host,
            monitor,
            location,
            stopped: stopped.id,
            recovered: recovered.id,
            auditId: audit[0].id,
          });
          const count = async () =>
            (await get('notifications')).items.filter((n) => n.stage === 'SERVICE_MONITOR').length;
          assert.equal(await count(), 2);
          const scope = { scopeType: 'SERVER', scopeId: host };
          const period = { startsAt: Date.now() - 1000, endsAt: Date.now() + 600000 };
          const preview = await post('maintenance-windows/preview', scope);
          const impact = await post('maintenance-windows/impact', { serverIds: [host], ...period });
          assert.equal(impact.services.length, 1);
          const window = await post('maintenance-windows', {
            ...scope,
            ...period,
            reason: '现场检修',
            revision: preview.revision,
          });
          await refresh('STOPPED');
          assert.match((await get(base + '/events')).items[0].message, /维护窗口/);
          assert.equal(await count(), 2);
          await refresh('RUNNING');
          await post('maintenance-windows/' + window.id + '/end', {});
          assert.equal(await count(), 2);
          await checkViewer(viewer, monitor, host);
          await page.goto('/#/service-management');
          await page.getByText(name, { exact: true }).first().click();
          await page.getByRole('link', { name: '服务日志', exact: true }).click();
          await page
            .getByText(/room-light initial snapshot/)
            .first()
            .waitFor();
          await snap(driver + '-' + preset + '-logs');
          await page.setViewportSize({ width: 390, height: 845 });
          await fit();
          const hit = (await get('resources/search?kind=MONITOR&q=' + encodeURIComponent(name)))
            .items[0];
          assert.equal(hit.id, monitor);
          assert.equal(
            (await ctx.call('POST', 'resources/resolve', { refs: [hit.ref] }, 200)).items[0].href,
            '#/service-management/' + monitor,
          );
          assert.deepEqual(errors, []);
          if (!full)
            assert.deepEqual(
              requests.filter((r) =>
                /\/(projects|execution-graph|delivery|deployments|artifacts|operations)(\/|$)/.test(
                  r,
                ),
              ),
              [],
            );
          assert.equal(
            (await sql("select id from projects where id<>'00000000-0000-4f70-8000-000000000001'"))
              .length,
            0,
          );
          console.log(
            driver,
            preset,
            'browser selection, stopped/recovered, maintenance, viewer denied',
          );
        });
        assert.ok(ssh.dispatched.some((s) => s.includes('journalctl')));
        assert.ok(!ssh.dispatched.some((s) => /\b(restart|stop|start)\b/.test(s)));
        if (full) return;
        await serve({ VEYOPS_PRESET: 'full' }, async ({ get, post }) => {
          const p = await post('projects', {
            name: '受控交付',
            slug: 'delivery',
            services: [{ name: '发布版', slug: 'api' }],
          });
          project = p.id;
          linked = p.services[0].id;
          await post('service-monitors', {
            name: '关联服务',
            projectId: project,
            serviceId: linked,
            locations: [
              {
                serverId: host,
                type: 'SYSTEMD',
                selector: { kind: 'SYSTEMD_UNIT', unit },
                monitorEnabled: true,
                alertsEnabled: true,
                logsEnabled: true,
              },
            ],
          });
          await eventually(
            async () =>
              (await get('service-monitors/' + linked)).locations[0].observation?.status ===
              'RUNNING',
            18000,
          );
          checked = (await get('service-monitors/' + linked)).locations[0].observation.checkedAt;
          assert.equal((await get('service-monitors')).items.length, 2);
        });
        await serve(selection, async ({ get, call, post }) => {
          assert.deepEqual(
            (await get('service-monitors')).items.map((m) => m.id),
            [monitor],
          );
          for (const suffix of [
            '',
            '/events',
            '/logs/entries',
            '/logs/sources',
            '/logs/observations',
          ])
            await call('GET', 'service-monitors/' + linked + suffix, undefined, 404);
          await call('POST', 'service-monitors/' + linked + '/refresh', {}, 404);
          await call(
            'PATCH',
            'service-monitors/' + linked,
            { name: '非法修改', expectedRevision: 1 },
            404,
          );
          await call(
            'POST',
            'service-monitors',
            {
              name: '非法绑定',
              projectId: project,
              serviceId: linked,
              locations: [
                {
                  serverId: host,
                  type: 'SYSTEMD',
                  selector: { kind: 'SYSTEMD_UNIT', unit },
                  monitorEnabled: true,
                  alertsEnabled: true,
                  logsEnabled: true,
                },
              ],
            },
            403,
          );
          assert.deepEqual(
            (await get('resources/search?kind=MONITOR&q=' + encodeURIComponent('关联服务'))).items,
            [],
          );
          await post('service-monitors/' + monitor + '/refresh', {});
          assert.equal((await get('service-monitor-activity')).monitoredLocations, 1);
          assert.equal(
            (await get('service-monitors/' + monitor)).locations[0].observation.status,
            'RUNNING',
          );
        });
        await serve({ VEYOPS_PRESET: 'full' }, async ({ get }) => {
          const restored = await get('service-monitors/' + linked);
          assert.equal(restored.projectId, project);
          assert.equal(restored.serviceId, linked);
          assert.equal(restored.locations[0].observation.checkedAt, checked);
          assert.equal((await get('service-monitors/' + monitor)).locations[0].id, location);
          assert.equal(
            (await get('service-monitors/' + monitor + '/events')).items.filter(
              (e) => e.status === 'STOPPED',
            ).length,
            2,
          );
          assert.ok(
            (await get('service-monitors/' + linked + '/events')).items.some(
              (e) => e.status === 'RUNNING',
            ),
          );
          assert.equal(
            (
              await sql(
                'select location_id from service_monitor_observations where location_id=?',
                location,
              )
            ).length,
            1,
          );
        });
        assert.ok(ssh.dispatched.some((s) => s.includes('journalctl')));
        assert.ok(!ssh.dispatched.some((s) => /\b(restart|stop|start)\b/.test(s)));
        proof.linkedMonitor = linked;
        console.log(
          driver,
          'PASS full -> standalone -> full, no stray sample or detached project link',
        );
      },
      respond,
    );
  });
  await saveProof(proof);
}
const args = process.argv.slice(2),
  drivers = args.filter((s) => !s.startsWith('--'));
for (const driver of drivers.length ? drivers : ['sqlite', 'postgres']) {
  assert.ok(['sqlite', 'postgres'].includes(driver));
  if (!args.includes('--full')) await verify(driver, 'monitor');
  if (!args.includes('--reduced')) await verify(driver, 'full');
}
