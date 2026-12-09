import { shellQuote } from '../pipelines/pipeline.validation';
import type { ProbeObservation } from './address-probe.types';
import { allowedV6, deniedV4, deniedV6, headerBudget } from './address-probe-http';

const cidrs = (ranges: [string, number][]) =>
  JSON.stringify(ranges.map(([network, bits]) => network + '/' + bits));

// Runs in the selected host's network and CA environment. Keep socket selection
// and TLS verification in the same process to pin DNS and preserve SNI.
const remoteProbe = String.raw`import base64, ipaddress, json, re, signal, socket, ssl, sys, time
from urllib.parse import urlsplit

started = time.monotonic()
expiry = None
diagnose = len(sys.argv) > 2
trace = {"addresses": [], "connectedIp": None, "stage": None, "durations": {}}
stage_start = started
def advance(stage):
    global stage_start
    now = time.monotonic()
    if trace["stage"]: trace["durations"][trace["stage"]] = round((now-stage_start)*1000)
    trace["stage"] = stage
    stage_start = now
def result(status, category, code=None):
    advance(None if code is not None else trace["stage"])
    print(json.dumps({**({"trace":trace} if diagnose else {}), "status":status, "category":category, "httpStatus":code,
          "latencyMs":round((time.monotonic()-started)*1000), "certExpiresAt":expiry}))
def timeout(signum, frame):
    raise TimeoutError()
def ranges(entries):
    return [ipaddress.ip_network(cidr) for cidr in entries]
deny4 = ranges(${cidrs(deniedV4)})
allow6 = ranges(${cidrs(allowedV6)})
deny6 = ranges(${cidrs(deniedV6)})
def allowed(raw):
    addr = ipaddress.ip_address(raw)
    if addr.version == 4:
        return not any(addr in net for net in deny4)
    return any(addr in net for net in allow6) and not any(addr in net for net in deny6)

def probe():
    global expiry
    url = urlsplit(base64.b64decode(sys.argv[1]).decode("ascii"))
    secure = url.scheme == "https"
    port = url.port or (443 if secure else 80)
    if not url.hostname or url.scheme not in ("http","https") or url.username or url.password:
        return result("UNKNOWN", "POLICY")
    try: ipaddress.ip_address(url.hostname); literal = True
    except ValueError: literal = False
    advance("TCP" if literal else "DNS")
    records = socket.getaddrinfo(url.hostname, port, type=socket.SOCK_STREAM)
    if any(not allowed(r[4][0]) for r in records):
        return result("UNKNOWN", "POLICY")
    if not literal:
        trace["addresses"] = list(dict.fromkeys(r[4][0] for r in records[:16]))
        advance("TCP")
    connection = None
    only_timeouts = bool(records)
    for family, socktype, proto, _, addr in records[:16]:
        candidate = socket.socket(family, socktype, proto)
        try:
            candidate.settimeout(2)
            candidate.connect(addr)
            trace["connectedIp"] = candidate.getpeername()[0]
            connection = candidate
            break
        except OSError as error:
            only_timeouts = only_timeouts and isinstance(error, TimeoutError)
            candidate.close()
            if time.monotonic() - started >= 7: raise TimeoutError()
    if connection is None:
        return result("DOWN", "TIMEOUT" if only_timeouts else "NETWORK")
    with connection:
        connection.settimeout(5)
        advance("TLS" if secure else "HTTP")
        stream = ssl.create_default_context().wrap_socket(connection, server_hostname=url.hostname) if secure else connection
        with stream:
            if secure:
                advance("HTTP")
                expiry = 1000 * ssl.cert_time_to_seconds(stream.getpeercert()["notAfter"])
            path = url.path or "/"
            if url.query: path += "?" + url.query
            request = ("GET " + path + " HTTP/1.1\r\nHost: " + url.netloc +
                       "\r\nConnection: close\r\nUser-Agent: VeyOps-Address-Probe/1\r\n\r\n")
            stream.sendall(request.encode("ascii"))
            with stream.makefile("rb") as response:
                remaining = ${headerBudget}
                for _ in range(8):
                    line = response.readline(remaining + 1)
                    remaining -= len(line)
                    if remaining <= 0: raise ValueError()
                    match = re.fullmatch(rb"HTTP/1\.[01] ([1-5][0-9]{2})(?: [^\r\n]*)?\r?\n", line)
                    if not match: raise ValueError()
                    code = int(match[1])
                    while remaining > 0:
                        line = response.readline(remaining + 1)
                        remaining -= len(line)
                        if not line or remaining < 0: raise ValueError()
                        if line in (b"\r\n", b"\n"): break
                    else: raise ValueError()
                    if code >= 200 or code == 101:
                        good = 200 <= code < 400
                        return result("UP" if good else "DOWN", "OK" if good else "HTTP", code)
                raise ValueError()

signal.signal(signal.SIGALRM, timeout)
signal.alarm(8)
try: probe()
except ssl.SSLError: result("DOWN", "TLS")
except TimeoutError: result("DOWN", "TIMEOUT")
except (OSError, ValueError): result("DOWN", "NETWORK")
finally: signal.alarm(0)`;

export function remoteProbeCommand(url: URL, diagnostic = false) {
  const encoded = Buffer.from(url.href, 'ascii').toString('base64');
  return (
    'python3 -I -c ' +
    shellQuote(remoteProbe) +
    ' ' +
    shellQuote(encoded) +
    (diagnostic ? ' trace' : '')
  );
}

export function parseRemoteProbe(
  stdout: string | undefined,
  tls: boolean,
): ProbeObservation | undefined {
  if (!stdout || stdout.length > 1024) return;
  let row;
  try {
    row = JSON.parse(stdout);
  } catch {
    return;
  }
  if (!row || typeof row !== 'object') return;
  const { status, category, httpStatus, latencyMs, certExpiresAt } = row;
  const response =
    typeof httpStatus === 'number' &&
    Number.isInteger(httpStatus) &&
    httpStatus >= 100 &&
    httpStatus <= 599;
  const allowed =
    status === 'UP'
      ? category === 'OK' && response && httpStatus >= 200 && httpStatus < 400
      : status === 'DOWN'
        ? (category === 'HTTP' && response && (httpStatus === 101 || httpStatus >= 400)) ||
          (httpStatus === null &&
            (category === 'NETWORK' || category === 'TIMEOUT' || (tls && category === 'TLS')))
        : status === 'UNKNOWN' && category === 'POLICY' && httpStatus === null;
  if (
    !allowed ||
    !Number.isSafeInteger(latencyMs) ||
    latencyMs < 0 ||
    (certExpiresAt !== null &&
      (!tls || category === 'TLS' || !Number.isSafeInteger(certExpiresAt) || certExpiresAt <= 0))
  )
    return;
  return { status, category, httpStatus, latencyMs, certExpiresAt };
}
