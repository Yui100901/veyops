import { useEffect, useRef, useState, type FormEvent } from 'react';
import { api, message, navigate, useResource } from '../../api';
import { ErrorBanner, Field, Loading, RefreshButton, Section } from '../../components';
import type { Server, ServerGroup } from '../../models';
import type { RegistryConnection, SubmittedImageTask } from './image-types';
import { ImageOperationForm, ImageTaskLinks } from './ImageOperationForm';
import { deliveryPath } from '../delivery/delivery-route';

type RepositoryPage = { repositories: string[]; next?: string };
type TagPage = {
  tags: string[];
  next?: string;
  artifacts: {
    artifactId: string;
    projectId: string;
    name: string;
    reference: string;
    digest: string;
  }[];
};

function usePageCursor() {
  const [pages, setPages] = useState<string[]>([]);
  return {
    after: pages.at(-1),
    previous: () => setPages((p) => p.slice(0, -1)),
    next: (cursor: string) => setPages((p) => [...p, cursor]),
  };
}

function PageActions({
  cursor,
  next,
}: {
  cursor: ReturnType<typeof usePageCursor>;
  next?: string;
}) {
  if (!cursor.after && !next) return null;
  return (
    <div className="workbench-actions image-pagination">
      <button
        type="button"
        className="button secondary small"
        disabled={!cursor.after}
        onClick={cursor.previous}
      >
        上一页
      </button>
      <button
        type="button"
        className="button secondary small"
        disabled={!next}
        onClick={() => next && cursor.next(next)}
      >
        下一页
      </button>
    </div>
  );
}

function RepositoryTags({
  registry,
  repository,
  tag,
  tagAfter,
  selected,
  toggle,
}: {
  registry: RegistryConnection;
  repository: string;
  tag?: string;
  tagAfter?: string;
  selected: string[];
  toggle?: (ref: string) => void;
}) {
  const [request, setRequest] = useState({ pages: tag && tagAfter ? [tagAfter] : [], find: !!tag });
  const [data, setData] = useState<TagPage>();
  const [error, setError] = useState('');
  const [pages, setPages] = useState<string[]>([]);
  const [notFound, setNotFound] = useState(false);
  const matchedTag = useRef<HTMLLIElement>(null);
  useEffect(() => {
    const controller = new AbortController();
    async function load() {
      setData(undefined);
      setError('');
      setNotFound(false);
      // A tag may have moved since its search result was cached.
      let trail = request.pages;
      let tryFirstPage = request.find && trail.length > 0;
      for (;;) {
        const params = new URLSearchParams({ repository });
        const after = trail.at(-1);
        if (after) params.set('after', after);
        const page = await api<TagPage>(
          '/images/registries/' + encodeURIComponent(registry.id) + '/tags?' + params,
          { signal: controller.signal },
        );
        if (controller.signal.aborted) return;
        const found = !!tag && page.tags.includes(tag);
        if (request.find && !found) {
          if (tryFirstPage) {
            tryFirstPage = false;
            trail = [];
            continue;
          }
          if (page.next && !trail.includes(page.next)) {
            trail = [...trail, page.next];
            continue;
          }
        }
        setNotFound(request.find && !found);
        setPages(trail);
        setData(page);
        return;
      }
    }
    void load().catch((err) => {
      if (!controller.signal.aborted) setError(message(err));
    });
    return () => controller.abort();
  }, [registry.id, repository, request, tag]);
  useEffect(() => {
    if (request.find && data) matchedTag.current?.scrollIntoView({ block: 'nearest' });
  }, [request, data]);
  const cursor = {
    after: pages.at(-1),
    previous: () => setRequest({ pages: pages.slice(0, -1), find: false }),
    next: (next: string) => setRequest({ pages: [...pages, next], find: false }),
  };
  const reload = () => setRequest({ ...request, pages: data ? pages : request.pages });
  return (
    <Section title={repository} action={<RefreshButton onClick={reload} />} body="compact">
      <ErrorBanner error={error} retry={reload} />
      {!data && !error && <Loading />}
      {notFound && (
        <p className="field-note" role="status">
          当前镜像库中未找到标签 <code>{tag}</code>。
        </p>
      )}
      {data && (
        <>
          {data.tags.length ? (
            <ul className="image-tags">
              {data.tags.map((item) => {
                const ref =
                  registry.registryUrl.replace(/^https?:\/\//i, '').replace(/\/$/, '') +
                  '/' +
                  repository +
                  ':' +
                  item;
                return (
                  <li
                    key={item}
                    aria-current={tag === item || undefined}
                    ref={tag === item ? matchedTag : undefined}
                  >
                    {toggle ? (
                      <label className="checkbox-row">
                        <input
                          type="checkbox"
                          aria-label={'选择 ' + ref}
                          checked={selected.includes(ref)}
                          disabled={!selected.includes(ref) && selected.length >= 20}
                          onChange={() => toggle(ref)}
                        />
                        <code>{item}</code>
                      </label>
                    ) : (
                      <code>{item}</code>
                    )}
                  </li>
                );
              })}
            </ul>
          ) : (
            <p className="mini-empty">没有镜像标签</p>
          )}
          <PageActions cursor={cursor} next={data.next} />
          {Boolean(data.artifacts?.length) && (
            <div className="image-registry-artifacts">
              <h3>已登记的产物版本</h3>
              <ul>
                {data.artifacts.map((artifact) => (
                  <li key={artifact.artifactId}>
                    <a
                      className="text-link"
                      href={
                        '#' +
                        deliveryPath(artifact.projectId, 'artifacts', {
                          recordId: artifact.artifactId,
                        })
                      }
                    >
                      {artifact.name}
                    </a>
                    <code>{artifact.digest}</code>
                    {toggle && (
                      <label className="checkbox-row">
                        <input
                          type="checkbox"
                          aria-label={'按摘要选择 ' + artifact.name}
                          checked={selected.includes(artifact.reference)}
                          disabled={!selected.includes(artifact.reference) && selected.length >= 20}
                          onChange={() => toggle(artifact.reference)}
                        />
                        按摘要拉取
                      </label>
                    )}
                  </li>
                ))}
              </ul>
            </div>
          )}
        </>
      )}
    </Section>
  );
}

type OperationContext = { canOperate: boolean; servers: Server[]; groups: ServerGroup[] };
export function RegistryBrowser({
  registry,
  repository = '',
  tag,
  tagAfter,
  canOperate,
  servers,
  groups,
}: {
  registry: RegistryConnection;
  repository?: string;
  tag?: string;
  tagAfter?: string;
} & OperationContext) {
  const cursor = usePageCursor();
  const [draft, setDraft] = useState(repository);
  useEffect(() => setDraft(repository), [repository]);
  const [selected, setSelected] = useState<string[]>([]);
  const [pulling, setPulling] = useState(false);
  const [tasks, setTasks] = useState<SubmittedImageTask[]>([]);
  const params = cursor.after ? '?' + new URLSearchParams({ after: cursor.after }) : '';
  const catalog = useResource<RepositoryPage>(
    '/images/registries/' + encodeURIComponent(registry.id) + params,
  );
  function lookup(e: FormEvent) {
    e.preventDefault();
    openRepository(draft.trim());
  }
  function openRepository(name: string) {
    navigate('/images?' + new URLSearchParams({ registryId: registry.id, repository: name }));
  }
  return (
    <>
      <Section
        title="镜像库目录"
        body="compact"
        action={<RefreshButton onClick={catalog.reload} />}
      >
        <form onSubmit={lookup} className="workbench-filterbar image-repository-lookup">
          <Field label="镜像库路径">
            <input
              required
              maxLength={255}
              placeholder="team/app"
              value={draft}
              onChange={(e) => setDraft(e.target.value)}
            />
          </Field>
          <button type="submit" className="button secondary small">
            查看标签
          </button>
        </form>
        <ErrorBanner error={catalog.error} retry={catalog.reload} />
        {catalog.loading && <Loading />}
        {catalog.data && (
          <>
            {catalog.data.repositories.length ? (
              <ul className="image-repositories">
                {catalog.data.repositories.map((path) => (
                  <li key={path}>
                    <button
                      type="button"
                      className="button secondary small"
                      aria-pressed={repository === path}
                      onClick={() => openRepository(path)}
                    >
                      {path}
                    </button>
                  </li>
                ))}
              </ul>
            ) : (
              <p className="mini-empty">未列出镜像库，可直接输入镜像库路径查看标签。</p>
            )}
            <PageActions cursor={cursor} next={catalog.data.next} />
          </>
        )}
      </Section>
      {repository && (
        <RepositoryTags
          key={JSON.stringify([repository, tag, tagAfter])}
          registry={registry}
          repository={repository}
          tag={tag}
          tagAfter={tagAfter}
          selected={selected}
          toggle={
            canOperate
              ? (ref) =>
                  setSelected((old) =>
                    old.includes(ref) ? old.filter((x) => x !== ref) : [...old, ref],
                  )
              : undefined
          }
        />
      )}
      {canOperate &&
        selected.length > 0 &&
        (pulling ? (
          <ImageOperationForm
            operation="PULL"
            references={selected}
            registryId={registry.id}
            servers={servers}
            groups={groups}
            onClose={() => setPulling(false)}
            onDone={(results) => {
              setTasks(results);
              setSelected([]);
              setPulling(false);
            }}
          />
        ) : (
          <div className="workbench-actions">
            <button type="button" className="button primary" onClick={() => setPulling(true)}>
              拉取所选镜像（{selected.length}）
            </button>
            <button type="button" className="button secondary" onClick={() => setSelected([])}>
              清除选择
            </button>
          </div>
        ))}
      <ImageTaskLinks tasks={tasks} />
    </>
  );
}
