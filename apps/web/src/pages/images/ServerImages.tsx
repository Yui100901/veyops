import { useState } from 'react';
import { formatTime, useResource } from '../../api';
import { DeleteIconButton, ErrorBanner, Loading, RefreshButton, Section } from '../../components';
import type { Server, ServerGroup } from '../../models';
import { deliveryPath } from '../delivery/delivery-route';
import type { ImageAction, ImageInventory, ServerImage, SubmittedImageTask } from './image-types';
import { ImageOperationForm, ImageTaskLinks } from './ImageOperationForm';

export function ServerImages({
  serverId,
  canOperate,
  servers,
  groups,
}: {
  serverId: string;
  canOperate: boolean;
  servers: Server[];
  groups: ServerGroup[];
}) {
  const inventory = useResource<ImageInventory>('/images/servers/' + encodeURIComponent(serverId));
  const [term, setTerm] = useState('');
  const [selected, setSelected] = useState<string[]>([]);
  const [references, setReferences] = useState<Record<string, string>>({});
  const [action, setAction] = useState<ImageAction>();
  const [tasks, setTasks] = useState<SubmittedImageTask[]>([]);
  const [refreshing, setRefreshing] = useState(false);
  const data = inventory.data;
  const live = !!data && !data.stale && !inventory.error && !refreshing;
  function reference(image: ServerImage) {
    return references[image.imageId] ?? image.tags[0] ?? image.digests[0];
  }
  const sourceImages = (data?.items ?? [])
    .filter((image) => selected.includes(image.imageId))
    .map((image) => ({ serverId, imageId: image.imageId, reference: reference(image) }));
  const protectedSelection = data?.items.some(
    (i) => selected.includes(i.imageId) && i.artifacts.some((a) => a.match === 'IDENTITY'),
  );
  async function refresh() {
    if (refreshing) return;
    setRefreshing(true);
    setSelected([]);
    setReferences({});
    setAction(undefined);
    try {
      await inventory.reload();
    } finally {
      setRefreshing(false);
    }
  }
  const images = (data?.items ?? []).filter((i) =>
    [i.imageId, ...i.tags, ...i.digests].some((s) =>
      s.toLowerCase().includes(term.trim().toLowerCase()),
    ),
  );
  return (
    <Section
      title="镜像清单"
      body="compact"
      action={<RefreshButton onClick={refresh} />}
      subtitle={
        data?.observedAt
          ? (data.stale ? '最近成功盘点' : '盘点时间') + ' · ' + formatTime(data.observedAt)
          : undefined
      }
    >
      <ErrorBanner error={inventory.error || data?.error} retry={refresh} />
      {canOperate && (
        <div className="workbench-actions image-action-bar">
          <button
            type="button"
            className="button secondary small"
            onClick={() => setAction('PULL')}
          >
            拉取镜像
          </button>
          <button
            type="button"
            className="button secondary small"
            disabled={!live || !sourceImages.length}
            onClick={() => setAction('MIGRATE')}
          >
            迁移所选
          </button>
          <button
            type="button"
            className="button secondary small"
            disabled={!live || !sourceImages.length}
            onClick={() => setAction('EXPORT')}
          >
            导出所选
          </button>
          <DeleteIconButton
            label="删除所选镜像"
            disabled={!live || !sourceImages.length}
            onClick={() => setAction('DELETE')}
          />
          {!!sourceImages.length && <span>已选 {sourceImages.length} 个镜像</span>}
        </div>
      )}
      {action === 'DELETE' && protectedSelection && (
        <p className="field-note">所选镜像已关联产物。可打开对应的产物详情查看保留和清理情况。</p>
      )}
      {canOperate && action && (action === 'PULL' || live) && (
        <ImageOperationForm
          key={action}
          operation={action}
          sourceServerId={serverId}
          images={sourceImages}
          servers={servers}
          groups={groups}
          onClose={() => setAction(undefined)}
          onDone={(items) => {
            setTasks(items);
            setAction(undefined);
            setSelected([]);
          }}
        />
      )}
      <ImageTaskLinks tasks={tasks} />
      {inventory.loading || refreshing ? (
        <Loading />
      ) : (
        data && (
          <>
            {data.stale && (
              <p className="field-note" role="status">
                {data.observedAt
                  ? '当前显示最近一次成功盘点的清单。'
                  : '此服务器还没有可用的镜像清单。'}
              </p>
            )}
            {!!data.items.length && (
              <div className="image-filter">
                <input
                  type="search"
                  aria-label="筛选服务器镜像"
                  placeholder="名称、标签或镜像 ID"
                  value={term}
                  onChange={(e) => setTerm(e.target.value)}
                />
              </div>
            )}
            {images.length ? (
              <div className="table-scroll">
                <table className="image-inventory">
                  <thead>
                    <tr>
                      {canOperate && <th scope="col">选择</th>}
                      <th>镜像与标签</th>
                      <th>大小</th>
                      <th>创建时间</th>
                      <th>关联产物</th>
                    </tr>
                  </thead>
                  <tbody>
                    {images.map((image) => (
                      <tr key={image.imageId}>
                        {canOperate && (
                          <td>
                            <input
                              type="checkbox"
                              aria-label={'选择镜像 ' + (image.tags[0] ?? image.imageId)}
                              disabled={
                                !live ||
                                (!selected.includes(image.imageId) && selected.length >= 20)
                              }
                              checked={selected.includes(image.imageId)}
                              onChange={(e) =>
                                setSelected((previous) =>
                                  e.target.checked
                                    ? [...previous, image.imageId]
                                    : previous.filter((id) => id !== image.imageId),
                                )
                              }
                            />
                          </td>
                        )}
                        <td>
                          <strong>{image.tags.join('、') || '无标签镜像'}</strong>
                          {canOperate &&
                            selected.includes(image.imageId) &&
                            image.tags.length + image.digests.length > 1 && (
                              <label className="image-ref-choice">
                                操作引用
                                <select
                                  aria-label={'操作引用 ' + image.imageId}
                                  value={reference(image)}
                                  onChange={(e) =>
                                    setReferences({
                                      ...references,
                                      [image.imageId]: e.target.value,
                                    })
                                  }
                                >
                                  {[...image.tags, ...image.digests].map((ref) => (
                                    <option key={ref}>{ref}</option>
                                  ))}
                                </select>
                              </label>
                            )}
                          <code>{image.imageId}</code>
                          {image.digests.map((digest) => (
                            <code key={digest}>{digest}</code>
                          ))}
                        </td>
                        <td>{image.size || '—'}</td>
                        <td>{image.createdAt || '—'}</td>
                        <td>
                          <ImageArtifacts image={image} />
                        </td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              </div>
            ) : (
              !data.stale && (
                <p className="mini-empty">{term ? '没有匹配的镜像' : '此服务器没有本地镜像'}</p>
              )
            )}
          </>
        )
      )}
    </Section>
  );
}

function ImageArtifacts({ image }: { image: ServerImage }) {
  if (!image.artifacts.length) return <>—</>;
  return (
    <ul className="image-relationships">
      {image.artifacts.map((artifact) => (
        <li key={artifact.artifactId}>
          <a
            className="text-link"
            href={
              '#' + deliveryPath(artifact.projectId, 'artifacts', { recordId: artifact.artifactId })
            }
          >
            {artifact.name}
          </a>
          {artifact.match === 'TAG_CHANGED' && <small>标签已指向其他镜像</small>}
        </li>
      ))}
    </ul>
  );
}
