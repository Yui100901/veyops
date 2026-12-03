import { useState } from 'react';
import { formatTime, useResource } from '../../api';
import { ErrorBanner, Loading, RefreshButton, Section } from '../../components';
import type { Server, ServerGroup } from '../../models';
import { deliveryPath } from '../delivery/delivery-route';
import type { ImageInventory, ServerImage } from './image-types';

export function ServerImages({
  serverId,
}: {
  serverId: string;
  canOperate: boolean;
  servers: Server[];
  groups: ServerGroup[];
}) {
  const inventory = useResource<ImageInventory>('/images/servers/' + encodeURIComponent(serverId));
  const [term, setTerm] = useState('');
  const data = inventory.data;
  const images = (data?.items ?? []).filter((i) =>
    [i.imageId, ...i.tags, ...i.digests].some((s) =>
      s.toLowerCase().includes(term.trim().toLowerCase()),
    ),
  );
  return (
    <Section
      title="镜像清单"
      body="compact"
      action={<RefreshButton onClick={inventory.reload} />}
      subtitle={
        data?.observedAt
          ? (data.stale ? '最近成功盘点' : '盘点时间') + ' · ' + formatTime(data.observedAt)
          : undefined
      }
    >
      <ErrorBanner error={inventory.error || data?.error} retry={inventory.reload} />
      {inventory.loading ? (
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
                      <th>镜像与标签</th>
                      <th>大小</th>
                      <th>创建时间</th>
                      <th>关联产物</th>
                    </tr>
                  </thead>
                  <tbody>
                    {images.map((image) => (
                      <tr key={image.imageId}>
                        <td>
                          <strong>{image.tags.join('、') || '无标签镜像'}</strong>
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
