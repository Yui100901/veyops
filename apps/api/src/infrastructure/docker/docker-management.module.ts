import { Injectable, Module } from '@nestjs/common';
import { SshService, type SshTarget } from '../ssh/ssh.service';
import { DockerResources } from './resources';
import { prepareRecreation } from './recreation-plan';
import { recoverContainer, replaceContainer, type RecreationReceipt } from './recreation';

/** Application operations receive domain results; raw inspect configuration stays inside the adapter. */
@Injectable()
export class DockerManagement {
  constructor(private readonly ssh: SshService) {}
  preview(target: SshTarget, id: string, reference?: string) {
    return this.ssh.withDocker(target, { timeout: 30 }, async (e) => {
      const { summary, fingerprint } = await prepareRecreation(
        new DockerResources(e),
        id,
        reference,
      );
      return { summary, fingerprint };
    });
  }
  replace(
    target: SshTarget,
    r: RecreationReceipt,
    save: Parameters<typeof replaceContainer>[2],
    signal: AbortSignal,
  ) {
    return this.ssh.withDocker(target, { timeout: 160, signal }, (e) =>
      replaceContainer(new DockerResources(e), r, save, e.signal),
    );
  }
  restore(
    target: SshTarget,
    r: RecreationReceipt,
    signal: AbortSignal,
    discovered?: (id: string) => Promise<void>,
  ) {
    return this.ssh.withDocker(target, { timeout: 90, signal }, (e) =>
      recoverContainer(new DockerResources(e), r, discovered),
    );
  }
}
@Module({ providers: [DockerManagement], exports: [DockerManagement] })
export class DockerManagementModule {}

export { immutableRef, RecreationError, type RecreationSummary } from './recreation-plan';
export { candidateName, previousName, type RecreationReceipt } from './recreation';
