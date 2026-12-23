import { goWorkspaceCommand } from '../build-runner/go-workspace-command';
import { randomUUID } from 'node:crypto';
import { Readable } from 'node:stream';
import { StringDecoder } from 'node:string_decoder';
import { SecretRedactor } from '../ssh/secret-redactor';
import { containerFrames, containerPath } from './containers';
import {
  DockerEngine,
  EngineError,
  managerEngineSocket,
  readBytes,
  withLocalEngine,
} from './engine';
import { inspectImage, imageProgress, registryAuthHeader } from './images';

export interface BuildContainer {
  taskId: string;
  image: string;
  script: string;
  workspace: string;
  secretDirectory?: string;
  env: string[];
  isolatedSocket?: string;
}

export function buildContainerConfig(job: BuildContainer, imageId: string, nonce: string) {
  const mounts = [{ Type: 'bind', Source: job.workspace, Target: '/workspace', ReadOnly: false }];
  if (job.secretDirectory)
    mounts.push({
      Type: 'bind',
      Source: job.secretDirectory,
      Target: '/run/veyops',
      ReadOnly: true,
    });
  return {
    Image: imageId,
    Cmd: ['sh', '-eu', '-c', job.script],
    Tty: false,
    User: job.isolatedSocket ? '0:0' : (process.getuid?.() ?? 0) + ':' + (process.getgid?.() ?? 0),
    WorkingDir: '/workspace',
    Env: ['HOME=/tmp', 'npm_config_cache=/tmp/npm', 'XDG_CACHE_HOME=/tmp/cache', ...job.env],
    Labels: { 'io.veyops.build': nonce },
    HostConfig: {
      Mounts: mounts,
      CapDrop: ['ALL'],
      SecurityOpt: ['no-new-privileges'],
      PidsLimit: 128,
      Memory: 1024 ** 3,
      NanoCpus: 2e9,
      ReadonlyRootfs: true,
      Tmpfs: { '/tmp': 'rw,noexec,nosuid,size=256m' },
    },
  };
}

export async function runBuildContainer(
  job: BuildContainer,
  options: {
    signal: AbortSignal;
    timeout: number;
    secrets: string[];
    onData: (text: string, source: 'stdout' | 'stderr') => void;
  },
  connect = withLocalEngine,
) {
  const path = managerEngineSocket(job.isolatedSocket);
  const signal = AbortSignal.any([options.signal, AbortSignal.timeout(options.timeout * 1000)]);
  const nonce = randomUUID(),
    name = 'veyops-' + job.taskId + '-' + nonce;
  if (process.env.VEYOPS_WORKSPACE_COMMAND_GO_BINARY && connect === withLocalEngine)
    return goWorkspaceCommand(
      { container: { socket: path, name, config: buildContainerConfig(job, job.image, nonce) } },
      options,
    );
  let created: string | undefined,
    requested = false;
  try {
    return await connect(path, signal, async (engine) => {
      let image = await inspectImage(engine, job.image);
      if (!image) {
        await imageProgress(
          engine,
          '/images/create?' + new URLSearchParams({ fromImage: job.image }),
          registryAuthHeader(''),
        );
        image = await inspectImage(engine, job.image);
      }
      if (!image || !/^sha256:[a-f0-9]{64}$/.test(image.Id)) throw Error('无法确认构建容器镜像');
      const body = Readable.from([JSON.stringify(buildContainerConfig(job, image.Id, nonce))]);
      requested = true;
      const response = await engine.stream(
        '/containers/create?' + new URLSearchParams({ name }),
        'POST',
        body,
        { 'Content-Type': 'application/json' },
      );
      created = containerPath(JSON.parse((await readBytes(response)).toString('utf8')).Id);
      await readBytes(await engine.stream(created + '/start', 'POST'));
      const [logs, status] = await Promise.all([
        collectLogs(engine, created, options),
        engine
          .stream(created + '/wait?condition=not-running', 'POST')
          .then((res) => readBytes(res)),
      ]);
      const completed = JSON.parse(status.toString('utf8'));
      if (!Number.isInteger(completed.StatusCode) || completed.Error?.Message)
        throw Error('构建容器未返回可信的退出状态');
      return { exitCode: completed.StatusCode as number, ...logs };
    });
  } finally {
    if (requested)
      await connect(path, AbortSignal.timeout(30_000), async (engine) => {
        let own = created;
        if (!own) {
          try {
            const existing = await engine.json<{
              Id: string;
              Config: { Labels: Record<string, string> };
            }>('/containers/' + encodeURIComponent(name) + '/json');
            if (existing.Config.Labels?.['io.veyops.build'] !== nonce)
              throw Error('无法确认临时构建容器归属');
            own = containerPath(existing.Id);
          } catch (error) {
            if (error instanceof EngineError && error.status === 404) return;
            throw error;
          }
        }
        try {
          await readBytes(await engine.stream(own + '?force=1&v=1', 'DELETE'));
        } catch (error) {
          if (!(error instanceof EngineError && error.status === 404)) throw error;
        }
      }).catch(() => {
        throw Error('临时构建容器回收未确认，请核查 ' + name);
      });
  }
}

async function collectLogs(
  engine: DockerEngine,
  path: string,
  options: { secrets: string[]; onData: (text: string, source: 'stdout' | 'stderr') => void },
) {
  const stream = await engine.stream(path + '/logs?stdout=1&stderr=1&follow=1');
  const logs = { stdout: '', stderr: '' };
  const sources = ['stdout', 'stderr'] as const;
  const decoders = { stdout: new StringDecoder('utf8'), stderr: new StringDecoder('utf8') };
  const redactors = {
    stdout: new SecretRedactor(options.secrets),
    stderr: new SecretRedactor(options.secrets),
  };
  const emit = (source: (typeof sources)[number], text: string) => {
    if (text) {
      logs[source] += text;
      options.onData(text, source);
    }
  };
  let bytes = 0;
  for await (const frame of containerFrames(stream, false)) {
    bytes += frame.bytes.length;
    if (bytes > 5 * 1024 * 1024) throw Error('构建输出超过 5 MiB 限制');
    emit(frame.source, redactors[frame.source].write(decoders[frame.source].write(frame.bytes)));
  }
  for (const source of sources)
    emit(source, redactors[source].write(decoders[source].end()) + redactors[source].end());
  return logs;
}
