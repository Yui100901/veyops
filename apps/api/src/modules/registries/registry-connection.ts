import { BadRequestException, BadGatewayException } from '@nestjs/common';
import { createHash } from 'node:crypto';

const authOrigins: Record<string, { origin: string; path: string }> = {
  'https://registry-1.docker.io': { origin: 'https://auth.docker.io', path: '/token' },
  'https://registry.gitlab.com': { origin: 'https://gitlab.com', path: '/jwt/auth' },
};
const hubAliases = new Set(['docker.io', 'index.docker.io', 'registry-1.docker.io']);
const registryVersion = 'registry/2.0';

export function registryAddress(value: string): string {
  const input = value.trim().toLowerCase();
  const match = /^([a-z0-9](?:[a-z0-9.-]*[a-z0-9])?)(?::(\d{1,5}))?$/.exec(input);
  const host = match?.[1];
  const port = match?.[2];
  if (
    !host ||
    host.length > 253 ||
    host
      .split('.')
      .some(
        (label) => !label || label.length > 63 || label.startsWith('-') || label.endsWith('-'),
      ) ||
    (port && (Number(port) < 1 || Number(port) > 65535)) ||
    URL.parse(`https://${input}`)?.hostname !== host
  ) {
    throw new BadRequestException('请输入有效的 Registry 主机名和可选端口');
  }
  return port ? `${host}:${Number(port)}` : host;
}

interface RegistryCredentials {
  username: string;
  password: string;
}
export type RegistryConnectionResult = {
  success: boolean;
  authenticated: boolean;
  message: string;
};

function result(
  success: boolean,
  authenticated: boolean,
  message: string,
): RegistryConnectionResult {
  return { success, authenticated, message };
}

function challengeParameters(header: string): { realm: string; service?: string } | undefined {
  const bearer = /(?:^|,)\s*Bearer\s+([^]*?)(?=,\s*[a-z][a-z\d-]*\s+(?!\s*=)|$)/i.exec(header);
  if (!bearer) return undefined;
  const fields = new Map<string, string>();
  const parameter = /(?:^|,)\s*([a-z][a-z\d_-]*)\s*=\s*(?:"((?:[^"\\]|\\.)*)"|([^\s,]+))\s*/gi;
  for (const match of bearer[1]!.matchAll(parameter)) {
    const [, key, quoted, raw] = match;
    fields.set(key!.toLowerCase(), quoted?.replace(/\\(.)/g, '$1') ?? raw!);
  }
  const realm = fields.get('realm');
  return realm ? { realm, service: fields.get('service') } : undefined;
}

function tokenEndpoint(
  endpoint: URL,
  challenge: { realm: string; service?: string },
): URL | undefined {
  const url = URL.parse(challenge.realm);
  if (!url || url.protocol !== 'https:' || url.username || url.password || url.hash)
    return undefined;
  const known = authOrigins[endpoint.origin];
  const trusted =
    url.origin === endpoint.origin || (url.origin === known?.origin && url.pathname === known.path);
  if (!trusted) return undefined;
  if (challenge.service) url.searchParams.set('service', challenge.service);
  return url;
}

async function readToken(response: Response): Promise<string | undefined> {
  const reader = response.body?.getReader();
  if (!reader) return undefined;
  const chunks: Buffer[] = [];
  let size = 0;
  try {
    for (;;) {
      const { value, done } = await reader.read();
      if (done) break;
      size += value.byteLength;
      if (size > 16_384) return undefined;
      chunks.push(Buffer.from(value));
    }
    const body = JSON.parse(Buffer.concat(chunks).toString('utf8')) as {
      token?: unknown;
      access_token?: unknown;
    } | null;
    const token = body?.token ?? body?.access_token;
    return typeof token === 'string' && /^[A-Za-z0-9._~+/=-]{1,8192}$/.test(token)
      ? token
      : undefined;
  } finally {
    await reader.cancel().catch(() => undefined);
  }
}

export async function checkRegistryConnection(
  address: string,
  credentials?: RegistryCredentials,
): Promise<RegistryConnectionResult> {
  const host = hubAliases.has(address) ? 'registry-1.docker.io' : address;
  const endpoint = new URL(`https://${host}/v2/`);
  const signal = AbortSignal.timeout(10_000);
  const basic = credentials
    ? `Basic ${Buffer.from(`${credentials.username}:${credentials.password}`).toString('base64')}`
    : undefined;
  const request = (url: URL, authorization?: string) =>
    fetch(url, {
      signal,
      redirect: 'manual',
      headers: authorization ? { Authorization: authorization } : undefined,
    });
  const ping = async (authorization?: string) => {
    const response = await request(endpoint, authorization);
    const outcome = {
      status: response.status,
      version: response.headers.get('docker-distribution-api-version'),
      challenge: response.headers.get('www-authenticate') ?? '',
    };
    await response.body?.cancel().catch(() => undefined);
    return outcome;
  };
  const rejected = () => result(false, false, '镜像仓库拒绝访问，请检查凭据或访问权限');
  const invalid = () => result(false, false, '服务未返回有效的 Registry V2 响应');
  const success = (authenticated: boolean) =>
    result(
      true,
      authenticated,
      authenticated
        ? '连接与认证成功'
        : credentials
          ? '连接成功，仓库允许匿名访问，本次未验证凭据'
          : '匿名连接成功',
    );

  try {
    const initial = await ping();
    if (initial.status === 200)
      return initial.version === registryVersion ? success(false) : invalid();
    if (initial.status === 403) return rejected();
    if (initial.status !== 401 || initial.version !== registryVersion) return invalid();

    const challenge = challengeParameters(initial.challenge);
    let authorization: string | undefined;
    if (challenge) {
      const tokenUrl = tokenEndpoint(endpoint, challenge);
      if (!tokenUrl) return result(false, false, '镜像仓库的认证地址不受信任，未发送凭据');
      const response = await request(tokenUrl, basic);
      if (!response.ok) {
        await response.body?.cancel().catch(() => undefined);
        return response.status === 401 || response.status === 403 ? rejected() : invalid();
      }
      const token = await readToken(response);
      if (!token) return invalid();
      authorization = `Bearer ${token}`;
    } else if (/(?:^|,)\s*Basic(?:\s|,|$)/i.test(initial.challenge)) {
      if (!basic) return result(false, false, '镜像仓库要求认证，请关联凭据后重试');
      authorization = basic;
    } else {
      return result(false, false, '镜像仓库返回了不支持的认证方式');
    }

    const checked = await ping(authorization);
    if (checked.status === 401 || checked.status === 403) return rejected();
    return checked.status === 200 && checked.version === registryVersion
      ? success(Boolean(basic))
      : invalid();
  } catch {
    return result(
      false,
      false,
      signal.aborted ? '连接镜像仓库超时' : '无法建立 HTTPS 连接，请检查仓库地址、网络及 TLS 证书',
    );
  }
}

export async function registryImagePage(
  address: string,
  login: RegistryCredentials | undefined,
  repository?: string,
  after?: string,
) {
  const repo =
    /^[a-z0-9]+(?:(?:[._]|__|-+)[a-z0-9]+)*(?:\/[a-z0-9]+(?:(?:[._]|__|-+)[a-z0-9]+)*)*$/;
  const tag = /^[a-zA-Z0-9_][a-zA-Z0-9_.-]{0,127}$/;
  const valid = repository === undefined ? repo : tag;
  if (
    repository !== undefined &&
    (typeof repository !== 'string' || repository.length > 255 || !repo.test(repository))
  )
    throw new BadRequestException('请输入有效的镜像库路径');
  if (
    after !== undefined &&
    (typeof after !== 'string' || after.length > 255 || !valid.test(after))
  )
    throw new BadRequestException('镜像仓库分页标记无效');
  const host = hubAliases.has(address) ? 'registry-1.docker.io' : registryAddress(address);
  const endpoint = new URL(
    'https://' + host + '/v2/' + (repository ? repository + '/tags/list' : '_catalog'),
  );
  endpoint.searchParams.set('n', '100');
  if (after) endpoint.searchParams.set('last', after);
  const signal = AbortSignal.timeout(15000);
  const request = (url: URL, auth?: string) =>
    fetch(url, { signal, redirect: 'manual', headers: auth ? { Authorization: auth } : {} });
  try {
    let response = await request(endpoint);
    if (response.status === 401) {
      const header = response.headers.get('www-authenticate') ?? '';
      await response.body?.cancel();
      const challenge = challengeParameters(header);
      const basic = login
        ? 'Basic ' + Buffer.from(login.username + ':' + login.password).toString('base64')
        : undefined;
      let auth: string | undefined;
      if (challenge) {
        const tokenUrl = tokenEndpoint(endpoint, challenge);
        if (!tokenUrl) throw new BadGatewayException('镜像仓库认证地址不受信任');
        tokenUrl.searchParams.set(
          'scope',
          repository ? 'repository:' + repository + ':pull' : 'registry:catalog:*',
        );
        const grant = await request(tokenUrl, basic);
        if (grant.ok) {
          const token = await readToken(grant);
          if (token) auth = 'Bearer ' + token;
        } else await grant.body?.cancel();
      } else if (/(?:^|,)\s*Basic(?:\s|,|$)/i.test(header)) auth = basic;
      if (!auth) throw new BadGatewayException('镜像仓库拒绝认证，请检查凭据和读取权限');
      response = await request(endpoint, auth);
    }
    if (!response.ok) {
      await response.body?.cancel();
      throw new BadGatewayException(
        repository
          ? '无法读取镜像标签，请检查路径和权限'
          : '该镜像仓库未开放目录或凭据无权列举，请直接输入镜像库路径',
      );
    }
    const reader = response.body?.getReader();
    if (!reader) throw new Error();
    const chunks: Buffer[] = [];
    let size = 0;
    try {
      for (;;) {
        const { done, value } = await reader.read();
        if (done) break;
        size += value.byteLength;
        if (size > 2 * 1024 * 1024) throw new BadGatewayException('镜像仓库单页响应过大');
        chunks.push(Buffer.from(value));
      }
    } finally {
      await reader.cancel().catch(() => undefined);
    }
    const page = JSON.parse(Buffer.concat(chunks).toString());
    const entries: unknown =
      repository && page.tags === null ? [] : page[repository ? 'tags' : 'repositories'];
    if (
      !Array.isArray(entries) ||
      !entries.every((s) => typeof s === 'string' && s.length <= 255 && valid.test(s))
    )
      throw new Error();
    const links = response.headers.get('link');
    const link = links?.match(/<([^>]+)>\s*;\s*rel="?next"?/i);
    const cursor = link ? new URL(link[1]!, endpoint).searchParams.get('last') : null;
    if (
      links?.includes('next') &&
      (!cursor || cursor.length > 255 || !valid.test(cursor) || cursor === after)
    )
      throw new BadGatewayException('镜像仓库返回无效的分页标记');
    return { entries: entries as string[], next: cursor ?? undefined };
  } catch (error) {
    if (error instanceof BadGatewayException) throw error;
    throw new BadGatewayException('无法读取 Registry V2 响应，请检查网络、证书和仓库服务');
  }
}

export async function readRegistryManifest(
  address: string,
  repository: string,
  reference: string,
  credentials?: RegistryCredentials,
  cancellation?: AbortSignal,
): Promise<{ digest: `sha256:${string}`; bytes: Buffer } | 'MISSING'> {
  if (
    !/^[a-z0-9]+(?:[._-]+[a-z0-9]+)*(?:\/[a-z0-9]+(?:[._-]+[a-z0-9]+)*)*$/.test(repository) ||
    !/^(?:sha256:[a-f0-9]{64}|[A-Za-z0-9_][A-Za-z0-9_.-]{0,127})$/.test(reference)
  )
    throw new Error('Registry 清单不可验证');
  const host = hubAliases.has(address) ? 'registry-1.docker.io' : registryAddress(address);
  const endpoint = new URL('https://' + host + '/v2/' + repository + '/manifests/' + reference);
  const timeout = AbortSignal.timeout(15_000);
  const signal = cancellation ? AbortSignal.any([cancellation, timeout]) : timeout;
  const basic = credentials
    ? 'Basic ' + Buffer.from(credentials.username + ':' + credentials.password).toString('base64')
    : undefined;
  const request = (url: URL, authorization?: string, manifest = false) =>
    fetch(url, {
      signal,
      redirect: 'manual',
      headers: {
        ...(authorization && { Authorization: authorization }),
        ...(manifest && {
          Accept: [
            'application/vnd.oci.image.manifest.v1+json',
            'application/vnd.oci.image.index.v1+json',
            'application/vnd.docker.distribution.manifest.v2+json',
            'application/vnd.docker.distribution.manifest.list.v2+json',
          ].join(', '),
        }),
      },
    });
  try {
    let response = await request(endpoint, undefined, true);
    if (response.status === 401) {
      const header = response.headers.get('www-authenticate') ?? '';
      await response.body?.cancel().catch(() => undefined);
      const challenge = challengeParameters(header);
      let authorization: string | undefined;
      if (challenge) {
        const tokenUrl = tokenEndpoint(endpoint, challenge);
        if (!tokenUrl) throw new Error('Registry 清单不可验证');
        tokenUrl.searchParams.set('scope', 'repository:' + repository + ':pull');
        const tokenResponse = await request(tokenUrl, basic);
        if (!tokenResponse.ok) {
          await tokenResponse.body?.cancel().catch(() => undefined);
          throw new Error('Registry 鉴权失败');
        }
        const token = await readToken(tokenResponse);
        if (token) authorization = 'Bearer ' + token;
      } else if (/(?:^|,)\s*Basic(?:\s|,|$)/i.test(header)) {
        authorization = basic;
      }
      if (!authorization) throw new Error('Registry 清单不可验证');
      response = await request(endpoint, authorization, true);
    }
    if (!response.ok) {
      await response.body?.cancel().catch(() => undefined);
      if (
        response.status === 404 &&
        response.headers.get('docker-distribution-api-version') === registryVersion
      )
        return 'MISSING';
      throw new Error(
        response.status === 429
          ? 'Registry 限流 (429)'
          : response.status === 401 || response.status === 403
            ? 'Registry 鉴权失败'
            : 'Registry 清单请求失败 (' + response.status + ')',
      );
    }
    const reader = response.body?.getReader();
    if (!reader) throw new Error('Registry 清单不可验证');
    try {
      const hash = createHash('sha256');
      const chunks: Buffer[] = [];
      let size = 0;
      for (;;) {
        const { value, done } = await reader.read();
        if (done) break;
        size += value.byteLength;
        if (size > 4 * 1024 * 1024) throw new Error('Registry 清单不可验证');
        hash.update(value);
        chunks.push(Buffer.from(value));
      }
      return { digest: `sha256:${hash.digest('hex')}`, bytes: Buffer.concat(chunks) };
    } finally {
      await reader.cancel().catch(() => undefined);
    }
  } catch (e) {
    if (e instanceof Error && e.message.startsWith('Registry ')) throw e;
    throw new Error('Registry 网络或证书不可用');
  }
}
async function registryManifestDigest(
  ...args: Parameters<typeof readRegistryManifest>
): Promise<`sha256:${string}` | 'MISSING' | 'UNVERIFIABLE'> {
  try {
    const r = await readRegistryManifest(...args);
    return r === 'MISSING' ? r : r.digest;
  } catch {
    return 'UNVERIFIABLE';
  }
}

export async function checkRegistryManifest(
  address: string,
  repository: string,
  digest: string,
  credentials?: RegistryCredentials,
  cancellation?: AbortSignal,
): Promise<'AVAILABLE' | 'MISSING' | 'CHANGED' | 'UNVERIFIABLE'> {
  if (!/^sha256:[a-f0-9]{64}$/.test(digest)) return 'UNVERIFIABLE';
  const observed = await registryManifestDigest(
    address,
    repository,
    digest,
    credentials,
    cancellation,
  );
  if (observed === 'MISSING' || observed === 'UNVERIFIABLE') return observed;
  return observed === digest ? 'AVAILABLE' : 'CHANGED';
}

export async function registryTagDigests(
  address: string,
  repository: string,
  tags: string[],
  credentials?: RegistryCredentials,
) {
  const digests = new Map<string, string | null>(tags.map((tag) => [tag, null]));
  const pending = digests.keys();
  const deadline = AbortSignal.timeout(10_000);
  async function inspect() {
    for (const tag of pending) {
      if (deadline.aborted) return;
      const observed = await registryManifestDigest(
        address,
        repository,
        tag,
        credentials,
        deadline,
      );
      if (observed !== 'MISSING' && observed !== 'UNVERIFIABLE') digests.set(tag, observed);
    }
  }
  await Promise.all(Array.from({ length: Math.min(4, digests.size) }, inspect));
  return Object.fromEntries(digests);
}
