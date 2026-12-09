import { useResource } from '../../api';
import { ErrorBanner, Loading } from '../../components';
import { deliveryPath } from '../delivery/delivery-route';
import { ImageRebuildButton } from './ImageRebuild';
import { ImageArtifactLinks } from './ImageArtifactLinks';
import { ImageInventoryRow } from './ImageInventoryList';
import type { ServerImage } from './image-types';

export function preferredReference(image: ServerImage) {
  const refs = [...image.tags, ...image.digests];
  const registered = image.artifacts.find(
    (a) =>
      a.match === 'IDENTITY' &&
      a.reference &&
      refs.includes(a.reference) &&
      !a.reference.startsWith('veyops-build/'),
  );
  return registered?.reference ?? refs.find((ref) => !ref.startsWith('veyops-build/')) ?? refs[0];
}

function repositoryName(reference?: string) {
  if (!reference) return '无标签镜像';
  const [name] = reference.split('@');
  const colon = name.lastIndexOf(':');
  return colon > name.lastIndexOf('/') ? name.slice(0, colon) : name;
}

type Artifact = ServerImage['artifacts'][number];

function artifactLink(version: Artifact) {
  return '#' + deliveryPath(version.projectId, 'artifacts', { recordId: version.artifactId });
}

export function ServerImageRow({
  serverId,
  image,
  located,
  canOperate,
  selected,
  disabled,
  reference,
  onSelect,
  onReference,
}: {
  serverId: string;
  image: ServerImage;
  located: boolean;
  canOperate: boolean;
  selected: boolean;
  disabled: boolean;
  reference?: string;
  onSelect: (checked: boolean) => void;
  onReference: (reference: string) => void;
}) {
  const name = repositoryName(preferredReference(image));
  const shortId = image.imageId.replace(/^sha256:/, '').slice(0, 12);
  const refs = [...image.tags, ...image.digests];
  const linked = image.artifacts.filter((a) => a.match === 'IDENTITY');
  const drift = image.artifacts.filter((a) => a.match === 'TAG_CHANGED');
  const renderDetails = () => (
    <>
      <a
        className="button secondary small"
        href={
          '#/images?' + new URLSearchParams({ serverId, imageId: image.imageId, diagnose: '1' })
        }
      >
        关联诊断
      </a>
      <dl className="image-properties">
        <div>
          <dt>完整镜像 ID</dt>
          <dd>
            <code>{image.imageId}</code>
          </dd>
        </div>
        <div>
          <dt>大小</dt>
          <dd>{image.size || '—'}</dd>
        </div>
        <div>
          <dt>创建时间</dt>
          <dd>{image.createdAt || '—'}</dd>
        </div>
        {image.tags.length > 0 && (
          <div>
            <dt>镜像标签</dt>
            <dd>
              {image.tags.map((tag) => (
                <code key={tag}>{tag}</code>
              ))}
            </dd>
          </div>
        )}
        {image.digests.length > 0 && (
          <div>
            <dt>仓库摘要</dt>
            <dd>
              {image.digests.map((digest) => (
                <code key={digest}>{digest}</code>
              ))}
            </dd>
          </div>
        )}
        {linked.length > 0 && (
          <div>
            <dt>关联版本</dt>
            <dd>
              {linked.map((v) => (
                <a className="text-link" key={v.artifactId} href={artifactLink(v)}>
                  {v.projectName} / {v.name} · {v.artifactId.slice(0, 8)}
                  {v.relation === 'MATCHING_REFERENCE' ? ' · 同名同内容副本' : ' · 本机登记'}
                </a>
              ))}
            </dd>
          </div>
        )}
        {drift.length > 0 && (
          <div>
            <dt>标签变更记录</dt>
            <dd>
              {drift.map((v) => (
                <a className="text-link" key={v.artifactId} href={artifactLink(v)}>
                  {v.projectName} / {v.name} · {v.artifactId.slice(0, 8)}
                </a>
              ))}
            </dd>
          </div>
        )}
      </dl>
      {canOperate && !linked.length && (
        <ImageRebuildButton serverId={serverId} imageId={image.imageId} canOperate />
      )}
      <ImageUsage serverId={serverId} id={image.imageId} />
      {canOperate && selected && refs.length > 1 && (
        <label className="image-ref-choice">
          操作引用
          <select
            aria-label={'操作引用 ' + image.imageId}
            value={reference}
            onChange={(e) => onReference(e.target.value)}
          >
            {refs.map((ref) => (
              <option key={ref}>{ref}</option>
            ))}
          </select>
        </label>
      )}
    </>
  );
  return (
    <ImageInventoryRow
      name={name}
      located={located}
      selection={
        canOperate
          ? {
              label: '选择镜像 ' + name + ' ' + shortId,
              checked: selected,
              disabled,
              onChange: onSelect,
            }
          : undefined
      }
      details={{ label: '镜像详情 ' + shortId, render: renderDetails }}
    >
      <td className="image-short-id">
        <code title={image.imageId}>{shortId}</code>
      </td>
      <td>
        <ImageArtifactLinks artifacts={linked} />
        {drift.length > 0 && <span className="image-drift">标签指向已变化</span>}
      </td>
    </ImageInventoryRow>
  );
}

function ImageUsage({ serverId, id }: { serverId: string; id: string }) {
  const result = useResource<{
    platform: string;
    containers: { id: string; name: string; state: string }[];
    history: { id: string | null; size: number | null; created: number | null }[];
  }>('/images/servers/' + serverId + '/images/' + encodeURIComponent(id));
  if (result.error) return <ErrorBanner error={result.error} retry={result.reload} />;
  if (!result.data) return <Loading />;
  const { platform, containers, history } = result.data;
  return (
    <div>
      <p>
        平台 {platform} · 引用容器 {containers.length} 个
      </p>
      {!!containers.length && (
        <ul>
          {containers.map((c) => (
            <li key={c.id}>
              {c.name} · {c.state}
            </li>
          ))}
        </ul>
      )}
      <details>
        <summary>镜像构建历史（{history.length} 条）</summary>
        <ol>
          {history.map((layer, i) => (
            <li key={i}>
              <code>{layer.id ?? '无历史镜像 ID'}</code> ·{' '}
              {layer.size === null ? '大小未知' : layer.size.toLocaleString() + ' B'}
            </li>
          ))}
        </ol>
      </details>
    </div>
  );
}
