import { GitBranch } from 'lucide-react';
import {
  graphWorkbenchPath,
  type GraphWorkbenchScope,
} from '../execution-graph/graph-workbench-context';
import './service-card-flows.css';

export interface ServiceFlowCatalog {
  projectId: string;
  flows: { id: string; name: string; serviceIds: string[]; version?: number; inDraft: boolean }[];
}

export function ServiceCardFlows({
  projectId,
  serviceId,
  catalog,
  error,
  scope,
  showDrafts = false,
}: {
  projectId: string;
  serviceId: string;
  catalog?: ServiceFlowCatalog[];
  error?: string;
  scope: GraphWorkbenchScope;
  showDrafts?: boolean;
}) {
  const flows =
    catalog
      ?.find((project) => project.projectId === projectId)
      ?.flows.filter(
        (flow) =>
          flow.serviceIds.includes(serviceId) && (flow.version || (showDrafts && flow.inDraft)),
      ) ?? [];
  return (
    <div className="service-card-flows">
      <h4>关联执行流</h4>
      {flows.length ? (
        <ul className="service-card-flow-links">
          {flows.map((flow) => (
            <li key={flow.id}>
              <GitBranch size={14} aria-hidden="true" />
              <a
                className="text-link"
                href={
                  '#' +
                  graphWorkbenchPath(projectId, {
                    ...scope,
                    serviceId,
                    pane: flow.version ? 'run' : 'draft',
                    start: flow.id,
                    node: flow.id,
                    version: flow.version,
                  })
                }
              >
                {flow.name}
              </a>
              <span className="tag">{flow.version ? 'v' + flow.version : '草稿'}</span>
            </li>
          ))}
        </ul>
      ) : (
        <p className="field-note">
          {error ? '执行流暂不可用' : catalog ? '暂无关联执行流' : '正在加载执行流…'}
        </p>
      )}
    </div>
  );
}
