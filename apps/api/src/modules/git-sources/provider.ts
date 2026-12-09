import { httpCloneUrl } from '../projects/http-clone-url';
import type { GitProvider, GitSourcesSchema } from '../../core/database/git-sources';

export type Summary = Omit<GitSourcesSchema['git_source_repos'], 'source_id'>;
export const cloneKey = (url: string) =>
  /^https?:\/\//i.test(url)
    ? httpCloneUrl(url)
        .replace(/\/+$/, '')
        .replace(/\.git$/, '')
    : url;

export class SourceSyncError extends Error {
  constructor(readonly denied = false) {
    super(denied ? '凭据失效或账号无权列出仓库' : '仓库同步未完成，请核对来源后重试');
  }
}
function record(value: unknown): Record<string, unknown> {
  if (!value || typeof value !== 'object' || Array.isArray(value)) throw new SourceSyncError();
  return value as Record<string, unknown>;
}
function required(value: unknown, limit: number) {
  if (typeof value !== 'string' || !value.trim() || value.length > limit)
    throw new SourceSyncError();
  return value;
}
function summary(item: unknown, gitlab: boolean, instance: string): Summary {
  const row = record(item);
  const path = required(gitlab ? row.path_with_namespace : row.full_name, 1024);
  const split = path.lastIndexOf('/');
  if (split < 1 || split === path.length - 1) throw new SourceSyncError();
  const remote = row.id;
  if (
    !(typeof remote === 'number' && Number.isSafeInteger(remote) && remote > 0) &&
    !(typeof remote === 'string' && /^\d{1,24}$/.test(remote))
  )
    throw new SourceSyncError();
  function url(value: unknown) {
    const address = httpCloneUrl(required(value, 2048));
    if (new URL(address).origin !== new URL(instance).origin) throw new SourceSyncError();
    return address;
  }
  const vis =
    row.visibility ??
    (row.internal === true ? 'internal' : row.private === false ? 'public' : 'private');
  return {
    remote_id: String(remote),
    owner: path.slice(0, split),
    full_path: path,
    name: required(row.name, 255),
    description: typeof row.description === 'string' ? row.description.slice(0, 2000) : '',
    web_url: url(row.web_url ?? row.html_url),
    clone_url: url(gitlab ? row.http_url_to_repo : row.clone_url),
    default_branch:
      row.empty || row.empty_repo || !row.default_branch ? null : required(row.default_branch, 255),
    visibility: vis === 'public' ? 'public' : vis === 'internal' ? 'internal' : 'private',
    archived: row.archived === true ? 1 : 0,
  };
}

async function readPage(response: Response) {
  if (!response.body) throw new SourceSyncError();
  const chunks: Buffer[] = [];
  let bytes = 0;
  for await (const chunk of response.body as unknown as AsyncIterable<Uint8Array>) {
    bytes += chunk.length;
    if (bytes > 8 * 1024 * 1024) throw new SourceSyncError();
    chunks.push(Buffer.from(chunk));
  }
  const data: unknown = JSON.parse(Buffer.concat(chunks).toString('utf8'));
  if (!Array.isArray(data)) throw new SourceSyncError();
  return data;
}
export async function discover(
  source: { provider: GitProvider; instance: string; account: string },
  token?: string,
  request = fetch,
) {
  const { provider, instance, account } = source,
    lab = provider === 'GITLAB';
  const root =
    provider === 'GITHUB'
      ? instance === 'https://github.com'
        ? 'https://api.github.com'
        : instance + '/api/v3'
      : instance + (lab ? '/api/v4' : '/api/v1');
  const accountPath = '/users/' + encodeURIComponent(account);
  const current = lab ? '/projects' : '/user/repos';
  const endpoints = account
    ? [accountPath + (lab ? '/projects' : '/repos'), ...(token ? [current] : [])]
    : [current];
  const result = new Map<string, Summary>();
  const headers: Record<string, string> = { Accept: 'application/json' };
  if (token)
    headers[lab ? 'PRIVATE-TOKEN' : 'Authorization'] = lab
      ? token
      : (provider === 'GITEA' ? 'token ' : 'Bearer ') + token;
  const signal = AbortSignal.timeout(120000);
  for (const endpoint of endpoints) {
    const seen = new Set<string>();
    for (let page = 1; ; page++) {
      if (page > 1000) throw new SourceSyncError();
      const url = new URL(root + endpoint);
      url.searchParams.set(provider === 'GITEA' ? 'limit' : 'per_page', '100');
      url.searchParams.set('page', String(page));
      if (lab) {
        url.searchParams.set('order_by', 'id');
        url.searchParams.set('sort', 'asc');
        if (endpoint === current) url.searchParams.set('membership', 'true');
      }
      const response = await request(url, { headers, redirect: 'error', signal });
      if (!response.ok) {
        await response.body?.cancel();
        const rateLimited =
          response.headers.get('x-ratelimit-remaining') === '0' ||
          response.headers.has('retry-after');
        throw new SourceSyncError(!rateLimited && [401, 403, 404].includes(response.status));
      }
      // Providers may use a numeric next page or Web Link relations (quoted or bare).
      // Only inspect navigation metadata. Each request stays on the configured instance.
      const nextPage = response.headers.get('x-next-page');
      const link = (response.headers.get('link') ?? '').replace(/<[^>]*>/g, '');
      const relations = [...link.matchAll(/;\s*rel\s*=\s*(?:"([^"]*)"|([^;,\s]+))/gi)].flatMap(
        (match) => (match[1] ?? match[2]!).toLowerCase().split(/\s+/),
      );
      const more = Boolean(nextPage?.trim()) || relations.includes('next');
      const items = await readPage(response);
      if (!items.length) {
        if (more) throw new SourceSyncError();
        break;
      }
      let advanced = false;
      for (const raw of items) {
        const row = summary(raw, lab, instance);
        if (!seen.has(row.remote_id)) advanced = true;
        seen.add(row.remote_id);
        if (account && row.owner.toLowerCase() !== account.toLowerCase()) continue;
        if (
          token &&
          Object.values(row).some((value) => typeof value === 'string' && value.includes(token))
        )
          throw new SourceSyncError();
        result.set(row.remote_id, row);
      }
      if (!advanced || seen.size > 50000 || result.size > 50000) throw new SourceSyncError();
      if (!more && (nextPage === '' || relations.includes('prev') || relations.includes('first')))
        break;
    }
  }
  return [...result.values()];
}
