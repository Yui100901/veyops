import { lookup as systemLookup } from 'node:dns';
import { request as httpRequest, type IncomingMessage } from 'node:http';
import { request as httpsRequest } from 'node:https';
import { BlockList, isIP, type LookupFunction } from 'node:net';
import { performance } from 'node:perf_hooks';
import type { DiagnosticTrace, Phase } from './diagnostic-trace';
import { TLSSocket } from 'node:tls';
import type { ProbeObservation } from './address-probe.types';

export const headerBudget = 16 * 1024;
export const probeDeadlineMs = 12_000;

// Private LAN destinations are intentional. Deny special-use, metadata and
// translation ranges on the actual socket destination, including DNS answers.
export const deniedV4: [string, number][] = [
  ['0.0.0.0', 8],
  ['127.0.0.0', 8],
  ['169.254.0.0', 16],
  ['192.0.0.0', 24],
  ['224.0.0.0', 3],
  ['100.100.100.200', 32],
  ['168.63.129.16', 32],
];
export const allowedV6: [string, number][] = [
  ['2000::', 3],
  ['fc00::', 7],
];
export const deniedV6: [string, number][] = [
  ['2001::', 32],
  ['2002::', 16],
  ['fd00:ec2::', 64],
  ['fd20:ce::254', 128],
];
function subnetList(ranges: [string, number][], family: 'ipv4' | 'ipv6') {
  const list = new BlockList();
  for (const [network, bits] of ranges) list.addSubnet(network, bits, family);
  return list;
}
const deny4 = subnetList(deniedV4, 'ipv4');
const allow6 = subnetList(allowedV6, 'ipv6');
const deny6 = subnetList(deniedV6, 'ipv6');

export function permittedAddress(address: string) {
  const family = isIP(address);
  if (family === 4) return !deny4.check(address, 'ipv4');
  return (
    family === 6 &&
    !address.includes('%') &&
    allow6.check(address, 'ipv6') &&
    !deny6.check(address, 'ipv6')
  );
}

export function probeUrl(raw: string) {
  if (raw.length > 2048) return null;
  const url = URL.parse(raw);
  if (!url || !['http:', 'https:'].includes(url.protocol) || url.username || url.password)
    return null;
  const host = url.hostname
    .replace(/^\[|\]$/g, '')
    .replace(/\.$/, '')
    .toLowerCase();
  if (
    !host ||
    url.port === '0' ||
    host === 'localhost' ||
    host.endsWith('.localhost') ||
    host === 'metadata.google.internal' ||
    host === 'instance-data.ec2.internal' ||
    (isIP(host) && !permittedAddress(host))
  )
    return null;
  url.hash = '';
  return url;
}

export function observation(
  status: ProbeObservation['status'],
  category: ProbeObservation['category'],
  latencyMs: number | null = null,
  httpStatus: number | null = null,
  certExpiresAt: number | null = null,
): ProbeObservation {
  return { status, category, latencyMs, httpStatus, certExpiresAt };
}

export const checkedLookup: LookupFunction = (hostname, options, callback) => {
  systemLookup(hostname, { all: true }, (error, records) => {
    if (error) return callback(error, '', 0);
    if (!records.length)
      return callback(Object.assign(new Error('DNS'), { code: 'ENOTFOUND' }), '', 0);
    if (records.some((record) => !permittedAddress(record.address)))
      return callback(Object.assign(new Error('address policy'), { code: 'EPROBEPOLICY' }), '', 0);
    if (options.all) return callback(null, records.slice(0, 16));
    const record = records.find((row) => !options.family || row.family === options.family);
    if (!record) return callback(Object.assign(new Error('DNS'), { code: 'ENOTFOUND' }), '', 0);
    return callback(null, record.address, record.family);
  });
};

function certificateFailure(code: string) {
  return code === 'EPROTO' || /(?:CERT|TLS|SSL|ISSUER|SELF_SIGNED|VERIFY_LEAF)/i.test(code);
}

/** Run a single request. checkedLookup is invoked by the socket itself, so there is no second DNS lookup. */
export function readEndpoint(
  url: URL,
  signal: AbortSignal,
  lookup: LookupFunction = checkedLookup,
  ca?: string,
  trace?: DiagnosticTrace,
): Promise<ProbeObservation> {
  if (!probeUrl(url.href)) return Promise.resolve(observation('UNKNOWN', 'POLICY'));
  const started = performance.now();
  const elapsed = () => Math.max(0, Math.round(performance.now() - started));
  let stageStart = started;
  const advance = (next: Phase | null) => {
    if (!trace) return;
    const now = performance.now();
    if (trace.stage) trace.durations[trace.stage] = Math.round(now - stageStart);
    trace.stage = next;
    stageStart = now;
  };
  advance(isIP(url.hostname.replace(/^\[|\]$/g, '')) ? 'TCP' : 'DNS');
  const tracedLookup: LookupFunction = (host, options, callback) =>
    lookup(host, options, (err, address, family) => {
      if (!err && trace) {
        trace.addresses = Array.isArray(address)
          ? address.map((record) => record.address)
          : [address];
        advance('TCP');
      }
      callback(err, address, family);
    });
  return new Promise((resolve) => {
    const tls = url.protocol === 'https:';
    let certExpiresAt: number | null = null;
    const received = (response: IncomingMessage) => {
      advance(null);
      const code = response.statusCode ?? 0;
      response.destroy(); // Do not download response bodies or follow Location.
      const up = code >= 200 && code < 400;
      resolve(observation(up ? 'UP' : 'DOWN', up ? 'OK' : 'HTTP', elapsed(), code, certExpiresAt));
    };
    const options = {
      method: 'GET',
      agent: false as const,
      signal,
      lookup: trace ? tracedLookup : lookup,
      autoSelectFamily: true,
      maxHeaderSize: headerBudget,
      headers: { Connection: 'close', 'User-Agent': 'VeyOps-Address-Probe/1' },
    };
    const request = tls
      ? httpsRequest(url, { ...options, rejectUnauthorized: true, ca }, received)
      : httpRequest(url, options, received);
    request.on('socket', (socket) => {
      socket.once('connect', () => {
        if (trace) trace.connectedIp = socket.remoteAddress ?? null;
        advance(tls ? 'TLS' : 'HTTP');
      });
      if (socket instanceof TLSSocket) {
        socket.once('secureConnect', () => {
          advance('HTTP');
          const expiry = Date.parse(socket.getPeerCertificate().valid_to);
          if (socket.authorized && Number.isFinite(expiry)) certExpiresAt = expiry;
        });
      }
    });
    request.on('error', (error: NodeJS.ErrnoException) => {
      if (trace?.stage) advance(trace.stage);
      if (error.code === 'EPROBEPOLICY') return resolve(observation('UNKNOWN', 'POLICY'));
      const category =
        signal.aborted || error.code === 'ETIMEDOUT'
          ? 'TIMEOUT'
          : tls && certificateFailure(error.code ?? '')
            ? 'TLS'
            : 'NETWORK';
      resolve(observation('DOWN', category, elapsed(), null, certExpiresAt));
    });
    let interimBytes = 0;
    let interimResponses = 0;
    request.on('information', (info) => {
      interimBytes += info.rawHeaders.reduce(
        (size, value) => size + Buffer.byteLength(value) + 2,
        0,
      );
      if (++interimResponses >= 8 || interimBytes >= headerBudget)
        request.destroy(new Error('HTTP headers exceeded budget'));
    });
    request.on('upgrade', (_response, socket) => {
      advance(null);
      socket.destroy();
      resolve(observation('DOWN', 'HTTP', elapsed(), 101, certExpiresAt));
    });
    request.end();
  });
}
