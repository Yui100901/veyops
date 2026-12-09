import 'reflect-metadata';
import assert from 'node:assert/strict';
import { execFile } from 'node:child_process';
import { X509Certificate } from 'node:crypto';
import { mkdtemp, readFile, rm } from 'node:fs/promises';
import { createServer, type Server } from 'node:http';
import { createServer as createHttpsServer } from 'node:https';
import type { LookupFunction } from 'node:net';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { test, type TestContext } from 'node:test';
import { promisify } from 'node:util';
import type { SshOptions, SshService, SshTarget } from '../infrastructure/ssh/ssh.service';
import {
  checkedLookup,
  permittedAddress,
  probeUrl,
  readEndpoint,
} from '../modules/address-probes/address-probe-http';
import { newTrace } from '../modules/address-probes/diagnostic-trace';
import { AddressProbeTransport } from '../modules/address-probes/address-probe-transport.service';
import type { ProbeJob } from '../modules/address-probes/address-probe.types';

const run = promisify(execFile);
const loopback: LookupFunction = (_hostname, options, done) =>
  options.all ? done(null, [{ address: '127.0.0.1', family: 4 }]) : done(null, '127.0.0.1', 4);
const target: SshTarget = {
  id: 'observer',
  name: 'observer',
  host: 'ssh.test',
  port: 22,
  username: 'probe',
  credentialId: 'id',
  hostKeyFingerprint: 'pin',
};
const job = (url: string, onServer = false): ProbeJob => ({
  addressId: 'address',
  revision: 1,
  lease: 'lease',
  url,
  serverId: onServer ? target.id : null,
  target: onServer ? target : null,
});

async function listen(t: TestContext, server: Server, host = '127.0.0.1') {
  await new Promise<void>((resolve, reject) => {
    server.once('error', reject);
    server.listen(0, host, resolve);
  });
  t.after(
    () =>
      new Promise<void>((resolve) => {
        server.closeAllConnections();
        server.close(() => resolve());
      }),
  );
  const address = server.address();
  assert.ok(address && typeof address === 'object');
  return address.port;
}

async function certificate(t: TestContext, name: string) {
  const directory = await mkdtemp(join(tmpdir(), 'veyops-test-probe-'));
  t.after(() => rm(directory, { recursive: true, force: true }));
  const path = join(directory, 'cert.pem');
  const keyPath = join(directory, 'key.pem');
  await run('openssl', [
    'req',
    '-x509',
    '-newkey',
    'rsa:2048',
    '-sha256',
    '-nodes',
    '-days',
    '2',
    '-subj',
    '/CN=health.test',
    '-addext',
    'subjectAltName=' + name,
    '-keyout',
    keyPath,
    '-out',
    path,
  ]);
  const cert = await readFile(path, 'utf8');
  return {
    cert,
    key: await readFile(keyPath, 'utf8'),
    path,
    expires: Date.parse(new X509Certificate(cert).validTo),
  };
}

test('endpoints permit private LAN targets but reject unsafe identities, protocols and metadata routes', async () => {
  for (const ip of ['10.0.0.2', '192.168.5.9', 'fd00:1::2', '2001:db8::f'])
    assert.ok(permittedAddress(ip), ip);
  for (const ip of [
    '0.0.0.0',
    '127.5.6.3',
    '169.254.1.1',
    '100.100.100.200',
    '168.63.129.16',
    '::1',
    '::ffff:169.254.169.254',
    '64:ff9b::a9fe:a9fe',
    'fd00:ec2::254',
    'fd20:ce::254',
    'fe80::1',
    '224.0.1.2',
  ])
    assert.equal(permittedAddress(ip), false, ip);
  for (const url of [
    'http://127.1',
    'http://[::ffff:7f00:1]',
    'http://metadata.google.internal.',
    'file:///tmp',
    'http://dev:secret@web.lan',
    'http://server.lan:0',
    'http://app.localhost.',
  ])
    assert.equal(probeUrl(url), null, url);
  assert.equal(
    probeUrl('https://web.test/path?lang=zh#client')?.href,
    'https://web.test/path?lang=zh',
  );
  const code = await new Promise((resolve) =>
    checkedLookup('localhost', { all: true }, (error) => resolve(error?.code)),
  );
  assert.equal(code, 'EPROBEPOLICY');
});

test(
  'HTTP probes send one uncredentialed request, do not follow redirect, and stop before the body completes',
  { timeout: 10_000 },
  async (t) => {
    const visits: string[] = [];
    const srv = createServer((request, response) => {
      visits.push(request.url!);
      assert.equal(request.headers.authorization, undefined);
      assert.equal(request.headers.cookie, undefined);
      if (request.url === '/slow') return;
      if (request.url === '/large-header') {
        response.writeHead(200, { 'X-Padding': 'x'.repeat(17000) });
        response.end();
        return;
      }
      if (request.url === '/redirect') response.writeHead(302, { Location: '/should-not-visit' });
      else response.writeHead(502, { 'content-length': '999999' });
      response.flushHeaders();
    });
    const port = await listen(t, srv);
    const url = (path: string) => new URL('http://health.test:' + port + path);
    const redirect = await readEndpoint(url('/redirect'), AbortSignal.timeout(1000), loopback);
    assert.deepEqual(
      [redirect.status, redirect.httpStatus, redirect.certExpiresAt],
      ['UP', 302, null],
    );
    const bad = await readEndpoint(url('/bad'), AbortSignal.timeout(1000), loopback);
    assert.deepEqual([bad.category, bad.httpStatus, bad.certExpiresAt], ['HTTP', 502, null]);
    const timeout = await readEndpoint(url('/slow'), AbortSignal.timeout(100), loopback);
    assert.deepEqual([timeout.status, timeout.category], ['DOWN', 'TIMEOUT']);
    assert.equal(
      (await readEndpoint(url('/large-header'), AbortSignal.timeout(1000), loopback)).status,
      'DOWN',
    );
    assert.deepEqual(visits, ['/redirect', '/bad', '/slow', '/large-header']);
  },
);

test('TLS checks separate untrusted or wrong-name certificates from expiry of a validated peer', async (t) => {
  const cert = await certificate(t, 'DNS:health.test');
  const port = await listen(
    t,
    createHttpsServer(cert, (_req, res) => {
      res.writeHead(204);
      res.end();
    }),
  );
  const url = new URL('https://health.test:' + port);
  const bad = await readEndpoint(url, AbortSignal.timeout(2000), loopback);
  assert.deepEqual([bad.status, bad.category, bad.certExpiresAt], ['DOWN', 'TLS', null]);
  const good = await readEndpoint(url, AbortSignal.timeout(2000), loopback, cert.cert);
  assert.deepEqual([good.category, good.httpStatus, good.certExpiresAt], ['OK', 204, cert.expires]);
  const wrong = await readEndpoint(
    new URL('https://wrong.test:' + port),
    AbortSignal.timeout(2000),
    loopback,
    cert.cert,
  );
  assert.deepEqual([wrong.category, wrong.certExpiresAt], ['TLS', null]);
});

test('SSH failure, missing tools and invalid probe output leave endpoint state unknown', async () => {
  const scriptTarget = job('http://private.test', true);
  const ssh = (impl: unknown) => new AddressProbeTransport({ execute: impl } as SshService);
  for (const execute of [
    async () => {
      throw new Error('SSH diagnostic');
    },
    async () => ({ exitCode: 127 }),
    async () => ({ exitCode: 0, stdout: 'unexpected helper output' }),
    async () => ({
      exitCode: 0,
      stdout: JSON.stringify({
        status: 'UP',
        category: 'HTTP',
        httpStatus: 500,
        latencyMs: 1,
        certExpiresAt: null,
      }),
    }),
  ]) {
    const reading = await ssh(execute).check(scriptTarget, new AbortController().signal);
    assert.deepEqual(
      [reading.status, reading.category, reading.httpStatus],
      ['UNKNOWN', 'LOCATION', null],
    );
  }
  const policy = await ssh(undefined).check(
    job('http://169.254.169.254/latest', true),
    new AbortController().signal,
  );
  assert.deepEqual([policy.status, policy.category], ['UNKNOWN', 'POLICY']);
});

// This opt-in uses an address bound to the test machine: it cannot contact an
// arbitrary remote service. The production SSH command runs as an actual subprocess.
const localLan = process.env.VEYOPS_TEST_PROBE_LAN_ADDR;
test(
  'registered LAN probes on the manager and the selected SSH host use real HTTP and remote CA-verifying TLS',
  { skip: !localLan, timeout: 20_000 },
  async (t) => {
    assert.ok(localLan && permittedAddress(localLan));
    const cert = await certificate(t, 'IP:' + localLan);
    let reads = 0;
    const tlsPort = await listen(
      t,
      createHttpsServer(cert, (_req, res) => {
        ++reads;
        res.writeHead(200);
        res.end();
      }),
      localLan,
    );
    const httpPort = await listen(
      t,
      createServer((_req, res) => {
        ++reads;
        res.writeHead(503);
        res.end();
      }),
      localLan,
    );
    let trust = true,
      executions = 0;
    const transport = new AddressProbeTransport({
      async execute(selected: SshTarget, command: string, options: SshOptions) {
        assert.equal(selected.id, target.id);
        ++executions;
        const { stdout } = await run('/bin/sh', ['-c', command], {
          signal: options.signal,
          maxBuffer: 4096,
          env: {
            ...process.env,
            SSL_CERT_FILE: trust ? cert.path : '/nonexistent/test-ca',
            SSL_CERT_DIR: '/nonexistent/test-ca',
          },
        });
        return { exitCode: 0, stdout };
      },
    } as SshService);
    const signal = new AbortController().signal;
    for (const ssh of [false, true]) {
      const trace = newTrace();
      const r = await transport.check(
        job('http://' + localLan + ':' + httpPort + '/api', ssh),
        signal,
        trace,
      );
      assert.equal(trace.connectedIp, localLan);
      assert.equal(trace.durations.DNS, undefined);
      assert.ok(typeof trace.durations.HTTP === 'number');
      assert.deepEqual([r.status, r.httpStatus, r.certExpiresAt], ['DOWN', 503, null]);
    }
    const url = 'https://' + localLan + ':' + tlsPort;
    const trace = newTrace();
    const verified = await transport.check(job(url, true), signal, trace);
    assert.ok(typeof trace.durations.TLS === 'number');
    assert.equal(trace.stage, null);
    assert.deepEqual(
      [verified.status, verified.httpStatus, verified.certExpiresAt],
      ['UP', 200, cert.expires],
    );
    trust = false;
    const failed = newTrace();
    const invalid = await transport.check(job(url, true), signal, failed);
    assert.equal(failed.stage, 'TLS');
    assert.equal(failed.durations.HTTP, undefined);
    assert.deepEqual(
      [invalid.status, invalid.category, invalid.certExpiresAt],
      ['DOWN', 'TLS', null],
    );
    assert.equal(executions, 3);
    assert.equal(reads, 3);
  },
);
