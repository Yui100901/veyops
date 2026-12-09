import { DockerResourceReport } from './DockerResourceReport';
import { useEffect, useState } from 'react';
import { activeTask, formatTime, useResource } from '../../api';
import { DeleteIconButton, ErrorBanner, Loading, RefreshButton, Section } from '../../components';
import type { Server, ServerGroup, Task } from '../../models';
import { ImageInventoryList } from './ImageInventoryList';
import { ServerImageRow, preferredReference } from './ServerImageRow';
import type { ImageAction, ImageInventory, ServerImage, SubmittedImageTask } from './image-types';
import { ImageOperationForm, ImageTaskLinks } from './ImageOperationForm';
import { ImageImportForm } from './ImageImportForm';

export function ServerImages({
  serverId,
  imageId,
  diagnoseOnOpen = false,
  containerId,
  canOperate,
  servers,
  groups,
}: {
  serverId: string;
  imageId: string;
  diagnoseOnOpen?: boolean;
  containerId?: string;
  canOperate: boolean;
  servers: Server[];
  groups: ServerGroup[];
}) {
  const inventory = useResource<ImageInventory>('/images/servers/' + encodeURIComponent(serverId));
  const [term, setTerm] = useState(imageId);
  const [selected, setSelected] = useState<string[]>([]);
  const [references, setReferences] = useState<Record<string, string>>({});
  const [action, setAction] = useState<ImageAction | 'IMPORT'>();
  const [diagnose, setDiagnose] = useState(diagnoseOnOpen);
  const [tasks, setTasks] = useState<SubmittedImageTask[]>([]);
  const [pendingImport, setPendingImport] = useState('');
  const importTask = useResource<Task>(
    pendingImport ? '/tasks/' + pendingImport : null,
    pendingImport ? 2500 : 0,
  );
  const [refreshing, setRefreshing] = useState(false);
  const { reload: reloadInventory } = inventory;
  useEffect(() => {
    const task = importTask.data;
    if (task?.id !== pendingImport || !task || activeTask(task.status)) return;
    setPendingImport('');
    void reloadInventory();
  }, [pendingImport, importTask.data, reloadInventory]);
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
      action={
        <div className="workbench-actions">
          <button
            type="button"
            className="button secondary small"
            onClick={() => setDiagnose(true)}
          >
            资源诊断
          </button>
          <RefreshButton onClick={refresh} />
        </div>
      }
      subtitle={
        data?.observedAt
          ? (data.stale ? '最近成功盘点' : '盘点时间') + ' · ' + formatTime(data.observedAt)
          : undefined
      }
    >
      {diagnose && (
        <DockerResourceReport
          servers={servers}
          groups={groups}
          host={serverId}
          imageId={imageId}
          containerId={containerId}
          close={() => setDiagnose(false)}
        />
      )}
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
            onClick={() => setAction('IMPORT')}
          >
            导入镜像归档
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
          <button
            type="button"
            className="button secondary small"
            disabled={!live || sourceImages.length !== 1}
            onClick={() => setAction('TAG')}
          >
            添加标签
          </button>
          <button
            type="button"
            className="button secondary small"
            disabled={!live || sourceImages.length !== 1}
            onClick={() => setAction('UNTAG')}
          >
            移除标签
          </button>
          <button
            type="button"
            className="button secondary small"
            disabled={!live || !sourceImages.length}
            onClick={() => setAction('PUSH')}
          >
            推送到仓库
          </button>
          <button
            type="button"
            className="button secondary small"
            disabled={!live || sourceImages.length !== 1}
            onClick={() => setAction('CREATE_CONTAINER')}
          >
            创建容器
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
      {canOperate && action === 'IMPORT' && (
        <ImageImportForm
          serverId={serverId}
          serverName={servers.find((server) => server.id === serverId)?.name ?? serverId}
          onClose={() => setAction(undefined)}
          onDone={(items) => {
            setPendingImport(items[0]?.id ?? '');
            setTasks(items);
            setAction(undefined);
          }}
        />
      )}
      {canOperate && action && action !== 'IMPORT' && (action === 'PULL' || live) && (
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
            <ImageInventoryList
              label="服务器镜像清单"
              columns={['镜像名', '镜像 ID', '关联产物']}
              selectable={canOperate}
              expandable
              emptyMessage={
                !data.stale &&
                (locating
                  ? '本次盘点未找到此镜像 ID。'
                  : term
                    ? '没有匹配的镜像'
                    : '此服务器没有本地镜像')
              }
            >
              {images.map((image) => (
                <ServerImageRow
                  key={image.imageId}
                  serverId={serverId}
                  image={image}
                  located={locating}
                  canOperate={canOperate}
                  selected={selected.includes(image.imageId)}
                  disabled={!live || (!selected.includes(image.imageId) && selected.length >= 20)}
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
            </ImageInventoryList>
          </>
        )
      )}
    </Section>
  );
}
