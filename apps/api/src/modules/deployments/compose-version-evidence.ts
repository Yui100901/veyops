import type { ComposeReleaseEvidence } from '../service-configs/compose-template-reference';

export const dockerImageId = /^sha256:[a-f0-9]{64}$/;
export const dockerName = /^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,127}$/;
export const dockerPlatform = /^[a-z0-9_]+\/[a-z0-9_]+(?:\/[a-z0-9_.-]+)?$/;
export const replicaLimit = 100;

interface RunningReplica {
  name: string;
  service: string;
  imageId: string;
  reference: string;
}
export interface ComposeRuntime {
  replicas: RunningReplica[];
  platforms: Map<string, string>;
}

export function captureComposeServices(
  runtime: ComposeRuntime | undefined,
  pins: { imageReference: string; imageId: string }[],
) {
  if (!runtime?.replicas.length) return;
  const references = new Map(pins.map((pin) => [pin.imageReference, pin.imageId]));
  const seen = new Set<string>();
  const services = new Map<string, NonNullable<ComposeReleaseEvidence['runtimeImages']>[number]>();
  for (const row of runtime.replicas) {
    const expected = references.get(row.reference);
    if (expected && expected !== row.imageId) return;
    if (expected) seen.add(row.reference);
    const prior = services.get(row.service);
    if (prior && prior.imageId !== row.imageId) return;
    services.set(row.service, {
      service: row.service,
      imageId: row.imageId,
      platform: runtime.platforms.get(row.imageId) ?? null,
    });
  }
  if (seen.size !== references.size) return;
  return [...services.values()];
}
