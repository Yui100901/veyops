import { execFile } from 'node:child_process';
import { isAbsolute } from 'node:path';
import { promisify } from 'node:util';
import { remoteTrace, type DiagnosticTrace } from './diagnostic-trace';
import { Injectable } from '@nestjs/common';
import { SshService } from '../../infrastructure/ssh/ssh.service';
import { observation, probeDeadlineMs, probeUrl, readEndpoint } from './address-probe-http';
import { parseRemoteProbe, remoteProbeCommand } from './address-probe-remote';
import type { ProbeJob, ProbeObservation } from './address-probe.types';

const executeProbe = promisify(execFile);

@Injectable()
export class AddressProbeTransport {
  constructor(private readonly ssh: SshService) {}

  async check(
    job: ProbeJob,
    stop: AbortSignal,
    trace?: DiagnosticTrace,
  ): Promise<ProbeObservation> {
    const url = probeUrl(job.url);
    if (!url) return observation('UNKNOWN', 'POLICY');
    const signal = AbortSignal.any([stop, AbortSignal.timeout(probeDeadlineMs)]);
    if (job.serverId === null) {
      const binary = process.env.VEYOPS_ADDRESS_PROBE_GO_BINARY;
      if (!binary) return readEndpoint(url, signal, undefined, undefined, trace);
      if (!isAbsolute(binary)) return observation('UNKNOWN', 'LOCATION');
      try {
        const pending = executeProbe(binary, ['address-probe'], {
          signal,
          windowsHide: true,
          maxBuffer: 8192,
        });
        pending.child.stdin?.on('error', () => {}); // A cancelled child can close stdin before the write.
        pending.child.stdin?.end(url.href);
        const raw = JSON.parse((await pending).stdout);
        const stages = remoteTrace(raw.trace);
        delete raw.trace;
        const result = parseRemoteProbe(JSON.stringify(raw), url.protocol === 'https:');
        if (stages && result) {
          if (trace) Object.assign(trace, stages);
          return result;
        }
      } catch {
        /* A failed probe process has no endpoint observation. */
      }
      return observation('UNKNOWN', 'LOCATION');
    }
    if (!job.target || job.target.id !== job.serverId) return observation('UNKNOWN', 'LOCATION');
    try {
      let bytes = 0;
      const reply = await this.ssh.execute(job.target, remoteProbeCommand(url, !!trace), {
        timeout: probeDeadlineMs / 1000,
        signal,
        captureStdout: true,
        onData(text) {
          bytes += Buffer.byteLength(text);
          if (bytes > 4096) throw new Error('探测工具输出超过限制');
        },
      });
      if (reply.exitCode === 0) {
        let stdout = reply.stdout;
        let diagnostic: ReturnType<typeof remoteTrace>;
        if (trace) {
          const raw = JSON.parse(stdout ?? '');
          const checked = remoteTrace(raw.trace);
          if (!checked) return observation('UNKNOWN', 'LOCATION');
          diagnostic = checked;
          delete raw.trace;
          stdout = JSON.stringify(raw);
        }
        const parsed = parseRemoteProbe(stdout, url.protocol === 'https:');
        if (parsed) {
          if (trace && diagnostic) Object.assign(trace, diagnostic);
          return parsed;
        }
      }
    } catch {
      // SSH, its identity check or the remote interpreter failed. The endpoint
      // itself has not been observed, so this cannot be a HTTP failure.
    }
    return observation('UNKNOWN', 'LOCATION');
  }
}
