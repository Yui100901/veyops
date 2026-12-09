import { Injectable } from '@nestjs/common';
import { SshService } from '../../infrastructure/ssh/ssh.service';
import { observation, probeDeadlineMs, probeUrl, readEndpoint } from './address-probe-http';
import { parseRemoteProbe, remoteProbeCommand } from './address-probe-remote';
import type { ProbeJob, ProbeObservation } from './address-probe.types';

@Injectable()
export class AddressProbeTransport {
  constructor(private readonly ssh: SshService) {}

  async check(job: ProbeJob, stop: AbortSignal): Promise<ProbeObservation> {
    const url = probeUrl(job.url);
    if (!url) return observation('UNKNOWN', 'POLICY');
    const signal = AbortSignal.any([stop, AbortSignal.timeout(probeDeadlineMs)]);
    if (job.serverId === null) return readEndpoint(url, signal);
    if (!job.target || job.target.id !== job.serverId) return observation('UNKNOWN', 'LOCATION');
    try {
      let bytes = 0;
      const reply = await this.ssh.execute(job.target, remoteProbeCommand(url), {
        timeout: probeDeadlineMs / 1000,
        signal,
        captureStdout: true,
        onData(text) {
          bytes += Buffer.byteLength(text);
          if (bytes > 4096) throw new Error('探测工具输出超过限制');
        },
      });
      if (reply.exitCode === 0) {
        const parsed = parseRemoteProbe(reply.stdout, url.protocol === 'https:');
        if (parsed) return parsed;
      }
    } catch {
      // SSH, its identity check or the remote interpreter failed. The endpoint
      // itself has not been observed, so this cannot be a HTTP failure.
    }
    return observation('UNKNOWN', 'LOCATION');
  }
}
