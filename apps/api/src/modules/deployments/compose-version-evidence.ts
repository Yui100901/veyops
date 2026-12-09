import { shellQuote as q } from '../pipelines/pipeline.validation';
import type { ComposeReleaseEvidence } from '../service-configs/compose-template-reference';

export const dockerImageId = /^sha256:[a-f0-9]{64}$/;
const dockerName = /^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,127}$/;
const dockerPlatform = /^[a-z0-9_]+\/[a-z0-9_]+(?:\/[a-z0-9_.-]+)?$/;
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

// Read immutable container image configuration IDs. Registry manifest digests and
// mutable tags are different identifiers and must never be compared to these IDs.
export function readComposeRuntime(project: string, expectedImages: string[] = []) {
  return readRuntime('label=com.docker.compose.project=' + project, expectedImages);
}

export function readNamedContainer(name: string, expectedImage: string) {
  return readRuntime('name=^/' + name.replace(/\./g, '\\.') + '$', [expectedImage], name);
}

function readRuntime(selection: string, expectedImages: string[], name?: string) {
  const format = [
    '{{.Name}}',
    name ?? '{{index .Config.Labels "com.docker.compose.service"}}',
    '{{.Image}}',
    '{{.Config.Image}}',
    name ? 'False' : '{{index .Config.Labels "com.docker.compose.oneoff"}}',
    '{{.State.Running}}',
  ].join('|');
  const platformFormat =
    'VEYOPS_PLATFORM={{.Id}}|{{.Os}}/{{.Architecture}}{{with .Variant}}/{{.}}{{end}}';
  // Older engines omit Variant from the inspect result. Use OS/architecture
  // for their variant-less image records when the full template is unsupported.
  const basicPlatform = 'VEYOPS_PLATFORM={{.Id}}|{{.Os}}/{{.Architecture}}';
  return `set -f
members() { docker ps --filter ${q(selection)} --filter status=running --last ${replicaLimit + 1} --no-trunc --format '{{.ID}}'; }
ids=$(members) || exit 42
set -- $ids
test "$#" -le ${replicaLimit} || exit 42
for id do case "$id" in ''|*[!a-f0-9]*) exit 42 ;; esac; test "${'$'}{#id}" = 64 || exit 42; done
rows=
if test "$#" -gt 0; then rows=$(docker container inspect --format ${q(format)} -- "$@") || exit 42; fi
printf 'VEYOPS_MEMBERS_BEGIN\\n'
if test -n "$rows"; then printf '%s\\n' "$rows"; fi
printf 'VEYOPS_MEMBERS_END\\n'
images=$(printf '%s\\n' "$rows" | cut -d '|' -f 3)
set -- $(printf '%s\\n' $images ${expectedImages.map(q).join(' ')} | sort -u)
for image do
  case "$image" in sha256:*) ;; *) exit 42 ;; esac
  digest=${'$'}{image#sha256:}
  case "$digest" in *[!a-f0-9]*) exit 42 ;; esac; test "${'$'}{#digest}" = 64 || exit 42
done
if test "$#" -gt 0; then
  platforms=$(docker image inspect --format ${q(platformFormat)} -- "$@" 2>/dev/null) || {
    printf '%s\\n' "$platforms"
    docker image inspect --format ${q(basicPlatform)} -- "$@" 2>/dev/null || :
    platforms=
  }
  printf '%s\\n' "$platforms"
fi
after=$(members) || exit 42
test "$ids" = "$after" || exit 42
printf 'VEYOPS_MEMBERS_STABLE\\n'`;
}

export function parseComposeRuntime(output: string): ComposeRuntime | undefined {
  const data =
    /^VEYOPS_MEMBERS_BEGIN\n([\s\S]*?)^VEYOPS_MEMBERS_END\n([\s\S]*?)^VEYOPS_MEMBERS_STABLE$/m.exec(
      output,
    );
  if (!data || data[0]!.length > 96 * 1024) return;
  const lines = data[1]!.trim().split('\n').filter(Boolean);
  if (lines.length > replicaLimit) return;
  const replicas: RunningReplica[] = [];
  const names = new Set<string>();
  for (const line of lines) {
    const [rawName, service, imageId, reference, oneoff, running, ...extra] = line.split('|');
    const name = rawName?.replace(/^\//, '');
    if (oneoff?.toLowerCase() === 'true') continue;
    if (
      !name ||
      !dockerName.test(name) ||
      names.has(name) ||
      !service ||
      !dockerName.test(service) ||
      !imageId ||
      !dockerImageId.test(imageId) ||
      !reference ||
      !/^[a-zA-Z0-9._:@/-]{1,512}$/.test(reference) ||
      oneoff?.toLowerCase() !== 'false' ||
      running !== 'true' ||
      extra.length
    )
      return;
    names.add(name);
    replicas.push({ name, service, imageId, reference });
  }
  const platforms = new Map<string, string>();
  for (const line of data[2]!.trim().split('\n').filter(Boolean)) {
    const [key, platform] = line.split('|');
    if (!key?.startsWith('VEYOPS_PLATFORM=') || !platform || !dockerPlatform.test(platform)) return;
    const image = key.slice('VEYOPS_PLATFORM='.length);
    if (!dockerImageId.test(image)) return;
    if (!platforms.has(image)) platforms.set(image, platform);
  }
  return { replicas, platforms };
}

export function captureComposeServices(
  output: string,
  pins: { imageReference: string; imageId: string }[],
) {
  const runtime = parseComposeRuntime(output);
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
