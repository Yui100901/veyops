import type { ImageArchive } from './image-types';
import { ImageInventoryList, ImageInventoryRow } from './ImageInventoryList';
import './image-workspace.css';

export function ImageArchivePreview({ archive }: { archive: ImageArchive }) {
  return (
    <div className="image-archive-preview">
      <ImageInventoryList
        label="归档中的镜像"
        columns={['镜像标签', '镜像 ID', '平台']}
        emptyMessage="归档内没有镜像"
      >
        {archive.images.map((image) => (
          <ImageInventoryRow
            key={image.imageId}
            name={image.tags[0] ?? '无标签镜像'}
            nameContent={
              image.tags.length
                ? image.tags.map((tag) => <code key={tag}>{tag}</code>)
                : '无标签镜像'
            }
          >
            <td>
              <code>{image.imageId}</code>
            </td>
            <td>{[image.os, image.architecture, image.variant].filter(Boolean).join('/')}</td>
          </ImageInventoryRow>
        ))}
      </ImageInventoryList>
      <details>
        <summary>归档校验信息</summary>
        <dl className="image-properties">
          <div>
            <dt>文件大小</dt>
            <dd>{archive.sizeBytes.toLocaleString()} 字节</dd>
          </div>
          <div>
            <dt>SHA-256</dt>
            <dd>
              <code>{archive.checksum}</code>
            </dd>
          </div>
        </dl>
      </details>
    </div>
  );
}
