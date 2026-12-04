import { useEffect, useId, useRef, useState } from 'react';
import { ChevronDown, ChevronUp } from 'lucide-react';
import { deliveryPath } from '../delivery/delivery-route';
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

function groupVersions(artifacts: Artifact[]) {
  const groups = new Map<string, Artifact[]>();
  for (const artifact of artifacts) {
    const key = artifact.projectId + '/' + (artifact.definitionId ?? artifact.artifactId);
    const versions = groups.get(key);
    if (versions) versions.push(artifact);
    else groups.set(key, [artifact]);
  }
  return [...groups.values()];
}

function artifactLink(version: Artifact, definition = false) {
  const scope =
    definition && version.definitionId
      ? { artifactDefinitionId: version.definitionId }
      : { recordId: version.artifactId };
  return '#' + deliveryPath(version.projectId, 'artifacts', scope);
}

export function ServerImageRow({
  image,
  located,
  canOperate,
  selected,
  disabled,
  reference,
  onSelect,
  onReference,
}: {
  image: ServerImage;
  located: boolean;
  canOperate: boolean;
  selected: boolean;
  disabled: boolean;
  reference?: string;
  onSelect: (checked: boolean) => void;
  onReference: (reference: string) => void;
}) {
  const [open, setOpen] = useState(located);
  const row = useRef<HTMLTableRowElement>(null);
  useEffect(() => {
    if (located) row.current?.scrollIntoView({ block: 'nearest' });
  }, [located]);
  const detailsId = useId();
  const name = repositoryName(preferredReference(image));
  const shortId = image.imageId.replace(/^sha256:/, '').slice(0, 12);
  const refs = [...image.tags, ...image.digests];
  const groups = groupVersions(image.artifacts.filter((a) => a.match === 'IDENTITY'));
  const drift = image.artifacts.filter((a) => a.match === 'TAG_CHANGED');
  const Chevron = open ? ChevronUp : ChevronDown;
  return (
    <>
      <tr ref={row} className="image-summary-row" aria-current={located || undefined}>
        {canOperate && (
          <td className="image-check">
            <input
              type="checkbox"
              aria-label={'选择镜像 ' + name + ' ' + shortId}
              checked={selected}
              disabled={disabled}
              onChange={(e) => onSelect(e.target.checked)}
            />
          </td>
        )}
        <td className="image-name">
          <strong title={name}>{name}</strong>
        </td>
        <td className="image-short-id">
          <code title={image.imageId}>{shortId}</code>
        </td>
        <td>
          {groups.length ? (
            <ul className="image-relationships">
              {groups.map((versions) => {
                const first = versions[0];
                return (
                  <li key={first.artifactId}>
                    <a className="text-link" href={artifactLink(first, true)}>
                      {first.projectName} / {first.name}
                    </a>
                    {versions.length > 1 && <small>{versions.length} 个版本</small>}
                  </li>
                );
              })}
            </ul>
          ) : (
            '—'
          )}
          {drift.length > 0 && <span className="image-drift">标签指向已变化</span>}
        </td>
        <td className="image-disclosure">
          <button
            type="button"
            className="button secondary small"
            aria-expanded={open}
            aria-controls={open ? detailsId : undefined}
            aria-label={(open ? '收起' : '展开') + '镜像详情 ' + shortId}
            onClick={() => setOpen(!open)}
          >
            {open ? '收起' : '详情'}
            <Chevron size={14} aria-hidden="true" />
          </button>
        </td>
      </tr>
      {open && (
        <tr id={detailsId} className="image-detail-row">
          <td colSpan={canOperate ? 5 : 4}>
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
              {groups.length > 0 && (
                <div>
                  <dt>关联版本</dt>
                  <dd>
                    {groups.flatMap((versions) =>
                      versions.map((v) => (
                        <a className="text-link" key={v.artifactId} href={artifactLink(v)}>
                          {v.projectName} / {v.name} · {v.artifactId.slice(0, 8)}
                          {v.relation === 'MATCHING_REFERENCE'
                            ? ' · 同名同内容副本'
                            : ' · 本机登记'}
                        </a>
                      )),
                    )}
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
          </td>
        </tr>
      )}
    </>
  );
}
