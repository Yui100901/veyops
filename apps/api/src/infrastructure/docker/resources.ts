import { Readable } from 'node:stream';
import { DockerEngine, readBytes, EngineError } from './engine';
import { containerPath, type ContainerInspect } from './containers';
import { imageProgress } from './images';

/** Socket paths, Engine endpoints and HTTP encodings stay below the application layer. */
export class DockerResources {
  constructor(private readonly engine: DockerEngine) {}

  info() {
    return this.engine.json<{
      ID: string;
      ServerVersion: string;
      Driver: string;
      DockerRootDir: string;
    }>('/info');
  }
  async identity() {
    const { ID } = await this.info();
    if (typeof ID !== 'string' || !ID.trim()) throw Error('无法读取 Docker 引擎身份');
    return ID;
  }
  version() {
    return this.engine.json<{ Version: string }>('/version');
  }
  containers<T>(query: URLSearchParams) {
    return this.engine.json<T>('/containers/json?' + query);
  }
  container<T = ContainerInspect>(id: string) {
    return this.engine.json<T>(containerPath(id) + '/json');
  }
  async byName<T>(name: string) {
    if (!/^[a-zA-Z0-9][a-zA-Z0-9_.-]*$/.test(name)) throw Error('无效的容器名称');
    try {
      return await this.engine.json<T>('/containers/' + encodeURIComponent(name) + '/json');
    } catch (error) {
      if (error instanceof EngineError && error.status === 404) return null;
      throw error;
    }
  }
  networks<T>() {
    return this.engine.json<T>('/networks');
  }
  network<T>(id: string) {
    return this.engine.json<T>('/networks/' + encodeURIComponent(id));
  }
  volumeUsage<T>() {
    return this.engine.json<{ Volumes?: T[] | null }>('/system/df?type=volume');
  }
  volumes<T>() {
    return this.engine.json<T>('/volumes');
  }
  volume<T>(name: string) {
    return this.engine.json<T>('/volumes/' + encodeURIComponent(name));
  }
  async distribution(reference: string, auth: string) {
    const res = await this.engine.stream(
      '/distribution/' + encodeURIComponent(reference) + '/json',
      'GET',
      undefined,
      { 'X-Registry-Auth': auth },
    );
    return JSON.parse((await readBytes(res)).toString()) as {
      Descriptor?: { digest: string };
      Platforms?: { os: string; architecture: string; variant?: string }[];
    };
  }
  archiveImages(references: string[]) {
    return this.engine.stream(
      '/images/get?' + new URLSearchParams(references.map((ref) => ['names', ref])),
    );
  }
  images<T>() {
    return this.engine.json<T>('/images/json?all=1');
  }
  image<T>(id: string) {
    return this.engine.json<T>('/images/' + encodeURIComponent(id) + '/json');
  }
  history<T>(id: string) {
    return this.engine.json<T>('/images/' + encodeURIComponent(id) + '/history');
  }
  pull(reference: string, auth: string, platform?: string) {
    return imageProgress(
      this.engine,
      '/images/create?' +
        new URLSearchParams({ fromImage: reference, ...(platform && { platform }) }),
      auth,
    );
  }
  async create(name: string, body: object) {
    const res = await this.engine.stream(
      '/containers/create?' + new URLSearchParams({ name }),
      'POST',
      Readable.from([JSON.stringify(body)]),
      { 'Content-Type': 'application/json' },
    );
    const id = JSON.parse((await readBytes(res)).toString('utf8')).Id;
    containerPath(id);
    return id as string;
  }
  async restartPolicy(id: string, policy: { Name: string; MaximumRetryCount: number }) {
    await readBytes(
      await this.engine.stream(
        containerPath(id) + '/update',
        'POST',
        Readable.from([JSON.stringify({ RestartPolicy: policy })]),
        { 'Content-Type': 'application/json' },
      ),
    );
  }
  async rename(id: string, name: string) {
    await readBytes(
      await this.engine.stream(
        containerPath(id) + '/rename?' + new URLSearchParams({ name }),
        'POST',
      ),
    );
  }
  async removeStopped(id: string) {
    await readBytes(await this.engine.stream(containerPath(id) + '?force=0&v=0', 'DELETE'));
  }
  async control(id: string, action: 'START' | 'STOP' | 'RESTART') {
    await readBytes(
      await this.engine.stream(containerPath(id) + '/' + action.toLowerCase(), 'POST'),
    );
  }
}
