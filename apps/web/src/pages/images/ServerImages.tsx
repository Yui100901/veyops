import { useState } from 'react';
import { formatTime, useResource } from '../../api';
import { DeleteIconButton, ErrorBanner, Loading, RefreshButton, Section } from '../../components';
import type { Server, ServerGroup } from '../../models';
import { ServerImageRow, preferredReference } from './ServerImageRow';
import type { ImageAction, ImageInventory, ServerImage, SubmittedImageTask } from './image-types';
import { ImageOperationForm, ImageTaskLinks } from './ImageOperationForm';

export function ServerImages({
  serverId,
  imageId,
  canOperate,
  servers,
  groups,
}: {
  serverId: string;
  imageId: string;
  canOperate: boolean;
  servers: Server[];
  groups: ServerGroup[];
}) {
  const inventory = useResource<ImageInventory>('/images/servers/' + encodeURIComponent(serverId));
  const [term, setTerm] = useState(imageId);
  const [selected, setSelected] = useState<string[]>([]);
  const [references, setReferences] = useState<Record<string, string>>({});
  const [action, setAction] = useState<ImageAction>();
  const [tasks, setTasks] = useState<SubmittedImageTask[]>([]);
  const [refreshing, setRefreshing] = useState(false);
  const data = inventory.data;
  const live = !!data && !data.stale && !inventory.error && !refreshing;
  function reference(image: ServerImage) {
    return references[image.imageId] ?? preferredReference(image);
  }
  const sourceImages = (data?.items ?? [])
    .filter((image) => selected.includes(image.imageId))
    .map((image) => ({ serverId, imageId: image.imageId, reference: reference(image) }));
  const protectedSelection = data?.items.some(
    (i) => selected.includes(i.imageId) && i.artifacts.length > 0,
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
  const locating = Boolean(imageId) && term === imageId;
  const needle = term.trim().toLowerCase();
  const images = (data?.items ?? []).filter((image) =>
    locating
      ? image.imageId === imageId
      : [image.imageId, ...image.tags, ...image.digests].some((value) =>
          value.toLowerCase().includes(needle),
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
            {(!!data.items.length || Boolean(term)) && (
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
                      <th scope="col">镜像名</th>
                      <th scope="col">镜像 ID</th>
                      <th scope="col">关联产物</th>
                      <th scope="col" aria-label="镜像详情" />
                    </tr>
                  </thead>
                  <tbody>
                    {images.map((image) => (
                      <ServerImageRow
                        key={image.imageId}
                        image={image}
                        located={locating}
                        canOperate={canOperate}
                        selected={selected.includes(image.imageId)}
                        disabled={
                          !live || (!selected.includes(image.imageId) && selected.length >= 20)
                        }
                        reference={reference(image)}
                        onSelect={(checked) =>
                          setSelected((previous) =>
                            checked
                              ? [...previous, image.imageId]
                              : previous.filter((id) => id !== image.imageId),
                          )
                        }
                        onReference={(value) =>
                          setReferences((previous) => ({ ...previous, [image.imageId]: value }))
                        }
                      />
                    ))}
                  </tbody>
                </table>
              </div>
            ) : (
              !data.stale && (
                <p className="mini-empty">
                  {locating
                    ? '本次盘点未找到此镜像 ID。'
                    : term
                      ? '没有匹配的镜像'
                      : '此服务器没有本地镜像'}
                </p>
              )
            )}
          </>
        )
      )}
    </Section>
  );
}
