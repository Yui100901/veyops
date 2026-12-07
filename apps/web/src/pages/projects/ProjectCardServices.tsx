import { useLayoutEffect, useMemo, useRef, useState, type RefObject } from 'react';
import type { EntryOrigin } from '../../workspace-navigation';
import { ProjectAccessLinks, type ProjectAccessLink } from './ProjectAccessLinks';
import { projectResourcePath } from './project-workspace-route';

// When the project has no flows, allow about five ordinary flow rows of service details.
const emptyFlowBudgetRem = 17;

export function ProjectCardServices({
  project,
  origin,
  flowSection,
  hasFlows,
  expanded,
  onOverflowChange,
}: {
  project: {
    id: string;
    name: string;
    services: { id: string; name: string }[];
    addresses: ProjectAccessLink[];
  };
  origin: EntryOrigin;
  flowSection: RefObject<HTMLElement | null>;
  hasFlows: boolean;
  expanded: boolean;
  onOverflowChange: (overflow: boolean) => void;
}) {
  const list = useRef<HTMLUListElement>(null);
  const heading = useRef<HTMLDivElement>(null);
  const [fitCount, setFitCount] = useState(0);
  const { services, addresses } = project;
  const byService = useMemo(() => {
    const groups = new Map<string, ProjectAccessLink[]>();
    for (const address of addresses) {
      if (!address.serviceId) continue;
      const group = groups.get(address.serviceId);
      if (group) group.push(address);
      else groups.set(address.serviceId, [address]);
    }
    return groups;
  }, [addresses]);
  useLayoutEffect(() => {
    const items = list.current;
    const flows = flowSection.current;
    const header = heading.current;
    if (!items || !flows || !header) {
      onOverflowChange(false);
      return;
    }
    const cards = Array.from(items.children);
    const measure = () => {
      const flowBounds = flows.getBoundingClientRect();
      const bounds = items.getBoundingClientRect();
      // Reserve the service heading above this list. Hidden cards keep their
      // natural width and height, but occupy no grid row and have no focusable controls.
      const sectionTop = header.getBoundingClientRect().top;
      const budget = hasFlows
        ? flowBounds.height
        : emptyFlowBudgetRem * parseFloat(getComputedStyle(document.documentElement).fontSize);
      const available = budget - (bounds.top - sectionTop);
      const gap = parseFloat(getComputedStyle(items).rowGap) || 0;
      let used = 0;
      let count = 0;
      for (const card of cards) {
        const next = used + (count ? gap : 0) + card.getBoundingClientRect().height;
        if (next > available + 0.5) break;
        used = next;
        count++;
      }
      setFitCount(count);
      onOverflowChange(count < cards.length);
    };
    measure();
    const observer = new ResizeObserver(measure);
    observer.observe(flows);
    observer.observe(items);
    observer.observe(header);
    for (const card of cards) observer.observe(card);
    return () => observer.disconnect();
  }, [services, hasFlows, flowSection, onOverflowChange]);

  return (
    <section className="project-card-services" aria-label={project.name + '的服务'}>
      <div ref={heading} className="project-services-heading">
        <h3>服务访问</h3>
      </div>
      {!services.length ? (
        <p className="project-access-empty">暂无服务</p>
      ) : (
        <ul ref={list} className="project-access-services">
          {services.map((service, index) => {
            const hidden = !expanded && index >= fitCount;
            return (
              <li
                key={service.id}
                className="project-access-service"
                inert={hidden}
                aria-hidden={hidden || undefined}
              >
                <h4>
                  <a
                    className="text-link"
                    href={
                      '#' +
                      projectResourcePath(project.id, {
                        ...origin,
                        resource: 'services',
                        serviceId: service.id,
                      })
                    }
                  >
                    {service.name}
                  </a>
                </h4>
                <ProjectAccessLinks
                  addresses={byService.get(service.id) ?? []}
                  showEmpty
                  density="compact"
                  title=""
                />
              </li>
            );
          })}
        </ul>
      )}
    </section>
  );
}
