import { DockerResources } from '../../infrastructure/docker/resources';
import type { SshService, SshTarget } from '../../infrastructure/ssh/ssh.service';

export const configurationFields = {
  distribution: 'Linux 发行版',
  kernel: '内核版本',
  architecture: '处理器架构',
  processors: '在线逻辑 CPU 数',
  memory: '物理内存总量（KiB）',
  swap: '交换空间总量（KiB）',
  cgroup: 'cgroup 文件系统',
  docker: 'Docker Engine 版本',
  compose: 'Docker Compose 版本',
};

// All commands are fixed. Read the OS label as data, without sourcing shell code.
export const configurationProbe = `set -eu
export LC_ALL=C
test "$(uname -s)" = Linux
printf 'kernel=%s\\n' "$(uname -r)"
printf 'architecture=%s\\n' "$(uname -m)"
sed -n 's/^PRETTY_NAME=//p' /etc/os-release 2>/dev/null | head -n1 | sed 's/^"//;s/"$//;s/^/distribution=/'
getconf _NPROCESSORS_ONLN 2>/dev/null | sed 's/^/processors=/'
awk '/^MemTotal:/ {print "memory=" $2} /^SwapTotal:/ {print "swap=" $2}' /proc/meminfo
stat -f -c %T /sys/fs/cgroup 2>/dev/null | sed 's/^/cgroup=/'
if command -v dpkg-query >/dev/null 2>&1; then
  for pkg in docker-compose-plugin docker-compose-v2; do
    v=$(dpkg-query -W -f='\${db:Status-Abbrev} \${Version}' "$pkg" 2>/dev/null) || continue
    case "$v" in 'ii '*) printf 'compose=%s\\n' "\${v##* }"; break;; esac
  done
fi`;

export type ConfigurationField = keyof typeof configurationFields;
export type ConfigurationFacts = Partial<Record<ConfigurationField, string>>;
export type ConfigurationSample = {
  serverId: string;
  serverName: string;
  sampledAt: number;
  status: 'OK' | 'PARTIAL' | 'UNAVAILABLE';
  facts: ConfigurationFacts;
};

export async function sampleConfiguration(
  ssh: SshService,
  target: SshTarget,
  signal?: AbortSignal,
): Promise<ConfigurationSample> {
  let stdout = '';
  let overflow = false;
  let complete = false;
  try {
    const result = await ssh.execute(target, configurationProbe, {
      timeout: 15,
      signal,
      onData(text, stream) {
        if (stream !== 'stdout') return;
        if (stdout.length + text.length > 8192) {
          overflow = true;
          throw new Error('配置输出超过限制');
        }
        stdout += text;
      },
    });
    complete = result.exitCode === 0;
  } catch {
    // A disconnected host can still have returned complete fields before losing the channel.
  }
  const facts: ConfigurationFacts = {};
  if (!overflow) {
    const lines = stdout.split(/\r?\n/);
    if (!complete) lines.pop(); // Do not persist a value cut off by a disconnect.
    for (const line of lines) {
      const match = /^([a-z]+)=([^\p{C}]{1,200})$/u.exec(line);
      if (match && match[1] !== 'docker' && Object.hasOwn(configurationFields, match[1]!))
        facts[match[1] as ConfigurationField] = match[2];
    }
  }
  if (!signal?.aborted) {
    try {
      const version = await ssh.withDocker(target, { timeout: 5, signal }, (engine) =>
        new DockerResources(engine).version(),
      );
      if (typeof version.Version === 'string' && /^[a-zA-Z0-9+_.-]{1,128}$/.test(version.Version))
        facts.docker = version.Version;
    } catch {
      /* The host facts remain available. */
    }
  }
  const count = Object.keys(facts).length;
  return {
    serverId: target.id,
    serverName: target.name,
    sampledAt: Date.now(),
    status: !count
      ? 'UNAVAILABLE'
      : complete && count === Object.keys(configurationFields).length
        ? 'OK'
        : 'PARTIAL',
    facts,
  };
}

export function compareConfigurationSamples(left: ConfigurationSample, right: ConfigurationSample) {
  // Preserve the original two-host API, which treats optional fields individually.
  const legacyHost = (sample: ConfigurationSample) => {
    const available = !!(sample.facts.kernel && sample.facts.architecture);
    return {
      id: sample.serverId,
      name: sample.serverName,
      status: available ? ('OK' as const) : ('UNAVAILABLE' as const),
      collectedAt: available ? sample.sampledAt : null,
    };
  };
  const baselineHost = legacyHost(left);
  const comparisonHost = legacyHost(right);
  const rows = (Object.keys(configurationFields) as ConfigurationField[]).map((key) => {
    const baseline = baselineHost.status === 'OK' ? (left.facts[key] ?? null) : null;
    const comparison = comparisonHost.status === 'OK' ? (right.facts[key] ?? null) : null;
    const status =
      baseline === null || comparison === null
        ? 'UNKNOWN'
        : baseline === comparison
          ? 'EQUAL'
          : 'DIFFERENT';
    return { key, label: configurationFields[key], baseline, comparison, status };
  });
  return { baseline: baselineHost, comparison: comparisonHost, rows };
}
