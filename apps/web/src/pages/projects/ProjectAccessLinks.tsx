import { useState } from 'react';
import { ArrowUpRight, Copy } from 'lucide-react';
import './project-access-links.css';
import { AddressProbeBadge } from './AddressProbe';
import type { AddressProbeSummary } from './address-probe-data';

export interface ProjectAccessLink {
  probe?: AddressProbeSummary | null;
  id: string;
  name: string;
  url: string;
  serviceName?: string | null;
  serviceId?: string | null;
  environmentName?: string | null;
}

export function projectAccessUrl(value: string) {
  try {
    const url = new URL(value);
    if (['http:', 'https:'].includes(url.protocol) && !url.username && !url.password)
      return url.href;
  } catch {
    return undefined;
  }
}

type AccessLink = ProjectAccessLink & { href: string };

export async function copyProjectAccessUrl(url: string) {
  try {
    if (navigator.clipboard?.writeText) {
      await navigator.clipboard.writeText(url);
      return true;
    }
  } catch {
    // LAN deployments over HTTP can still copy from a selected field.
  }
  const field = document.createElement('textarea');
  const focused = document.activeElement;
  field.value = url;
  field.readOnly = true;
  field.style.cssText = 'position: fixed; inset: 0 auto auto 0; opacity: 0';
  document.body.append(field);
  try {
    field.select();
    return document.execCommand('copy');
  } catch {
    return false;
  } finally {
    field.remove();
    if (focused instanceof HTMLElement) focused.focus({ preventScroll: true });
  }
}

type ProbeOptions = { projectId?: string; canEditProbes?: boolean; showProbeSettings?: boolean };

function AccessLinkList({
  links,
  compact,
  projectId,
  canEditProbes,
  showProbeSettings,
}: { links: AccessLink[]; compact: boolean } & ProbeOptions) {
  const [showUrls, setShowUrls] = useState(false);
  const [feedback, setFeedback] = useState('');

  async function copyAddress(link: AccessLink) {
    const copied = await copyProjectAccessUrl(link.url);
    if (!copied) setShowUrls(true);
    setFeedback(copied ? `已复制「${link.name}」的地址` : '复制失败，可手动选择完整地址并复制。');
  }

  return (
    <>
      <ul className="project-access-links">
        {links.map((link) => (
          <li className="project-access-actions" key={link.id}>
            <a
              className="project-access-link"
              href={link.href}
              target="_blank"
              rel="noopener noreferrer"
              aria-label={`打开「${link.name}」（新标签页）`}
            >
              <strong>{link.name}</strong>
              <ArrowUpRight size={16} aria-hidden="true" />
            </a>
            <button
              type="button"
              className="project-access-copy"
              aria-label={`复制「${link.name}」的地址`}
              onClick={() => void copyAddress(link)}
            >
              <Copy size={15} aria-hidden="true" />
              复制
            </button>
            <AddressProbeBadge
              addressId={link.id}
              name={link.name}
              probe={link.probe}
              canEdit={canEditProbes}
              showDisabled={showProbeSettings && canEditProbes}
              projectId={projectId}
            />
            {(!compact || showUrls) && <code className="project-access-url">{link.url}</code>}
          </li>
        ))}
      </ul>
      {compact && (
        <button
          type="button"
          className="text-link"
          aria-expanded={showUrls}
          onClick={() => setShowUrls((v) => !v)}
        >
          {showUrls ? '收起地址' : '显示地址'}
        </button>
      )}
      {feedback && (
        <p className="project-access-feedback" role="status">
          {feedback}
        </p>
      )}
    </>
  );
}

export function ProjectAccessLinks({
  addresses,
  density,
  showEmpty = false,
  title = '访问地址',
  ...probeOptions
}: {
  addresses: ProjectAccessLink[];
  density?: 'compact';
  showEmpty?: boolean;
  title?: string;
} & ProbeOptions) {
  const links = addresses.flatMap((address) => {
    const href = projectAccessUrl(address.url);
    return href ? [{ ...address, href }] : [];
  });
  if (!links.length && !showEmpty) return null;
  return (
    <div
      className={
        density === 'compact' ? 'project-access project-access--compact' : 'project-access'
      }
    >
      {title && <h4>{title}</h4>}
      {!links.length ? (
        <div className="project-access-empty">暂无访问地址</div>
      ) : (
        <AccessLinkList links={links} compact={density === 'compact'} {...probeOptions} />
      )}
    </div>
  );
}
