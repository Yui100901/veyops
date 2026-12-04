import { useState, type FormEvent } from 'react';
import { navigate, useResource } from '../../api';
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
  selected,
  toggle,
}: {
  registry: RegistryConnection;
  repository: string;
  selected: string[];
  toggle?: (ref: string) => void;
}) {
  const cursor = usePageCursor();
  const params = new URLSearchParams({ repository });
  if (cursor.after) params.set('after', cursor.after);
  const resource = useResource<TagPage>(
    '/images/registries/' + encodeURIComponent(registry.id) + '/tags?' + params,
  );
  return (
    <Section title={repository} action={<RefreshButton onClick={resource.reload} />} body="compact">
      <ErrorBanner error={resource.error} retry={resource.reload} />
      {resource.loading && <Loading />}
      {resource.data && (
        <>
          {resource.data.tags.length ? (
            <ul className="image-tags">
              {resource.data.tags.map((tag) => {
                const ref =
                  registry.registryUrl.replace(/^https?:\/\//i, '').replace(/\/$/, '') +
                  '/' +
                  repository +
                  ':' +
                  tag;
                return (
                  <li key={tag}>
                    {toggle ? (
                      <label className="checkbox-row">
                        <input
                          type="checkbox"
                          aria-label={'选择 ' + ref}
                          checked={selected.includes(ref)}
                          disabled={!selected.includes(ref) && selected.length >= 20}
                          onChange={() => toggle(ref)}
                        />
                        <code>{tag}</code>
                      </label>
                    ) : (
                      <code>{tag}</code>
                    )}
                  </li>
                );
              })}
            </ul>
          ) : (
            <p className="mini-empty">没有镜像标签</p>
          )}
          <PageActions cursor={cursor} next={resource.data.next} />
          {Boolean(resource.data.artifacts?.length) && (
            <div className="image-registry-artifacts">
              <h3>已登记的产物版本</h3>
              <ul>
                {resource.data.artifacts.map((artifact) => (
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
function RegistryBrowser({
  registry,
  canOperate,
  servers,
  groups,
}: { registry: RegistryConnection } & OperationContext) {
  const cursor = usePageCursor();
  const [repository, setRepository] = useState('');
  const [draft, setDraft] = useState('');
  const [selected, setSelected] = useState<string[]>([]);
  const [pulling, setPulling] = useState(false);
  const [tasks, setTasks] = useState<SubmittedImageTask[]>([]);
  const params = cursor.after ? '?' + new URLSearchParams({ after: cursor.after }) : '';
  const catalog = useResource<RepositoryPage>(
    '/images/registries/' + encodeURIComponent(registry.id) + params,
  );
  function lookup(e: FormEvent) {
    e.preventDefault();
    setRepository(draft.trim());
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
                      onClick={() => {
                        setRepository(path);
                        setDraft(path);
                      }}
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
          key={repository}
          registry={registry}
          repository={repository}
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

export function RegistryImages({
  registryId,
  ...context
}: { registryId: string } & OperationContext) {
  const registries = useResource<RegistryConnection[]>('/registries');
  const current = registries.data?.find((r) => r.id === registryId);
  return (
    <>
      <div className="panel image-source-controls">
        <Field label="来源仓库">
          <select
            value={registryId}
            onChange={(e) =>
              navigate(
                e.target.value
                  ? '/images/registry?' + new URLSearchParams({ registryId: e.target.value })
                  : '/images/registry',
              )
            }
          >
            <option value="">选择镜像仓库</option>
            {registryId && !current && <option value={registryId}>仓库不可用</option>}
            {registries.data?.map((r) => (
              <option key={r.id} value={r.id}>
                {r.name} · {r.registryUrl}
              </option>
            ))}
          </select>
        </Field>
        {registries.data?.length === 0 && (
          <a className="text-link" href="#/images/registries">
            配置镜像仓库
          </a>
        )}
      </div>
      <ErrorBanner error={registries.error} retry={registries.reload} />
      {current && <RegistryBrowser key={current.id} registry={current} {...context} />}
    </>
  );
}
