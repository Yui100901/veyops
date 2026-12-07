import type { DeploymentSelection, ServerGroup } from '../../models';
import { BatchStrategy, defaultExecutionOptions } from '../operations/BatchTargets';
import {
  BatchTargetPicker,
  resolveSelectedServerIds,
  useBatchTargetResources,
} from '../operations/CompactTargetPicker';
import { serverResourceHref } from '../infrastructure/server-resource-route';
import './deployment-selection.css';

export const useDeploymentInventory = useBatchTargetResources;

export function deploymentSelection(value?: DeploymentSelection | null): DeploymentSelection {
  return {
    serverIds: value?.serverIds ?? [],
    groupIds: value?.groupIds ?? [],
    strategy: value?.strategy,
    maxParallel: value?.maxParallel,
    failurePolicy: value?.failurePolicy,
  };
}

export function hasDeploymentSelection(value: DeploymentSelection) {
  return Boolean(value.serverIds?.length || value.groupIds?.length);
}

export function selectedDeploymentServers(selection: DeploymentSelection, groups: ServerGroup[]) {
  return [...resolveSelectedServerIds(selection, groups)];
}

export function DeploymentSelectionPicker({
  projectId,
  inventory,
  value,
  onChange,
  disabled,
  showCreateActions,
}: {
  projectId?: string;
  inventory: ReturnType<typeof useDeploymentInventory>;
  value: DeploymentSelection;
  onChange: (value: DeploymentSelection) => void;
  disabled?: boolean;
  showCreateActions?: boolean;
}) {
  const serverNames = new Map(inventory.servers.data?.map(({ id, name }) => [id, name]));
  const groupNames = new Map(inventory.groups.data?.map(({ id, name }) => [id, name]));
  const selected = selectedDeploymentServers(value, inventory.groups.data ?? []);
  const groupIds = value.groupIds ?? [];
  const origin = { projectId, returnPath: window.location.hash.slice(1) };
  return (
    <fieldset className="deployment-source-picker" disabled={disabled}>
      <BatchTargetPicker
        resources={inventory}
        selection={value}
        onChange={({ serverIds, groupIds }) => onChange({ ...value, serverIds, groupIds })}
        disabled={disabled}
        showCreateActions={showCreateActions}
      />
      {(selected.length > 0 || groupIds.length > 0) && (
        <details className="advanced-options">
          <summary>已选目标详情</summary>
          <div className="tags">
            {selected.map((id) => (
              <a
                key={id}
                className="tag text-link"
                href={serverResourceHref({ ...origin, serverId: id })}
                target="_blank"
                rel="noopener noreferrer"
              >
                {serverNames.get(id) ?? id}
              </a>
            ))}
            {groupIds.map((id) => (
              <a
                key={id}
                className="tag text-link"
                href={serverResourceHref({ ...origin, groupId: id })}
                target="_blank"
                rel="noopener noreferrer"
              >
                {groupNames.get(id) ?? id} · 分组
              </a>
            ))}
          </div>
        </details>
      )}
      <details className="advanced-options">
        <summary>执行策略</summary>
        {value.strategy === 'SEQUENTIAL' && (
          <p className="field-note">
            先按勾选顺序执行单台服务器，再执行分组成员。重复成员只执行一次。
          </p>
        )}
        <BatchStrategy
          projectId={projectId}
          disabled={disabled}
          options={{
            strategy: value.strategy ?? defaultExecutionOptions.strategy,
            maxParallel: value.maxParallel,
            failurePolicy: value.failurePolicy ?? defaultExecutionOptions.failurePolicy,
          }}
          onChange={(options) => onChange({ ...value, ...options })}
        />
      </details>
    </fieldset>
  );
}
