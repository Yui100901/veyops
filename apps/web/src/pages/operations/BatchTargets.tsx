import {
  defaultBatchParallelTargets,
  maxBatchParallelTargets,
  useExecutionDefaults,
} from '../projects/settings/useExecutionDefaults';
import { useState } from 'react';
import { Server as ServerIcon } from 'lucide-react';
import { Field, Status } from '../../components';
import { refreshResourceLists } from '../../api';
import { ResourceCreateLink } from '../../ResourceCreateLink';
import type { Server } from '../../models';
import type { SavedTargetDelta } from './SavedTargetPicker';
export { BatchTargetPicker, useBatchTargetResources } from './CompactTargetPicker';

export interface TargetSelection {
  savedTargetId?: string;
  serverIds?: string[];
  groupIds?: string[];
  deploymentTargetIds?: string[];
  tags?: string[];
  projectIds?: string[];
  environmentIds?: string[];
}

export function useBatchSelection(initial: TargetSelection = {}) {
  const [selection, setSelection] = useState<TargetSelection>(() =>
    initial.savedTargetId
      ? { savedTargetId: initial.savedTargetId }
      : {
          serverIds: initial.serverIds ?? [],
          groupIds: initial.groupIds ?? [],
        },
  );
  return { selection, setSelection };
}

export interface TargetPreview {
  count: number;
  targets: { id: string; name: string; host: string }[];
  targetHash: string;
  savedTarget?: SavedTargetDelta;
}

export interface ExecutionOptions {
  strategy: 'PARALLEL' | 'SEQUENTIAL';
  maxParallel?: number;
  failurePolicy: 'CONTINUE' | 'STOP';
}

export const defaultExecutionOptions: ExecutionOptions = {
  strategy: 'PARALLEL',
  failurePolicy: 'CONTINUE',
};

export function ServerPicker({
  servers,
  selected,
  setSelected,
  disabled,
}: {
  servers: Server[];
  selected: string[];
  setSelected: (ids: string[]) => void;
  disabled?: boolean;
}) {
  return (
    <div className="server-picker">
      {servers.length ? (
        servers.map((server) => (
          <label
            className={`server-option ${selected.includes(server.id) ? 'selected' : ''}`}
            key={server.id}
          >
            <input
              type="checkbox"
              checked={selected.includes(server.id)}
              disabled={disabled}
              onChange={(event) =>
                setSelected(
                  event.target.checked
                    ? [...selected, server.id]
                    : selected.filter((id) => id !== server.id),
                )
              }
            />
            <ServerIcon size={17} />
            <span>
              <strong>{server.name}</strong>
              <small>{server.host}</small>
            </span>
            <Status value={server.status} />
          </label>
        ))
      ) : (
        <div className="mini-empty">还没有服务器。</div>
      )}
      {!disabled && (
        <ResourceCreateLink
          href="#/servers?new=server"
          adminOnly
          onReturn={() => refreshResourceLists('/servers')}
        >
          接入服务器
        </ResourceCreateLink>
      )}
    </div>
  );
}

export function ResolvedTargets({ preview }: { preview: TargetPreview }) {
  return (
    <div className="confirmation-targets">
      {preview.targets.map((target) => (
        <span key={target.id}>
          <ServerIcon size={14} />
          {target.name}
          <small>{target.host}</small>
        </span>
      ))}
    </div>
  );
}

export function BatchStrategy({
  projectId,
  options,
  onChange,
  disabled,
  independentParallelTargets = false,
}: {
  projectId?: string;
  options: ExecutionOptions;
  onChange: (options: ExecutionOptions) => void;
  disabled?: boolean;
  independentParallelTargets?: boolean;
}) {
  const defaults = useExecutionDefaults(projectId);
  const parallelBatch = independentParallelTargets && options.strategy === 'PARALLEL';
  return (
    <div className="form-grid">
      <Field label="执行方式">
        <select
          value={options.strategy}
          disabled={disabled}
          onChange={(event) =>
            onChange({
              ...options,
              strategy: event.target.value as ExecutionOptions['strategy'],
              ...(independentParallelTargets &&
                event.target.value === 'PARALLEL' && { failurePolicy: 'CONTINUE' }),
            })
          }
        >
          <option value="PARALLEL">并行执行</option>
          <option value="SEQUENTIAL">顺序执行</option>
        </select>
      </Field>
      <Field
        label="本批同时执行的目标数"
        hint={projectId ? '留空使用项目生效值。' : '留空使用系统默认值。'}
      >
        <input
          type="number"
          min={1}
          max={maxBatchParallelTargets}
          value={options.strategy === 'SEQUENTIAL' ? 1 : (options.maxParallel ?? '')}
          placeholder={String(
            defaults.data?.defaultMaxParallelTargets ?? defaultBatchParallelTargets,
          )}
          disabled={disabled || options.strategy === 'SEQUENTIAL'}
          onChange={(event) =>
            onChange({
              ...options,
              maxParallel: event.target.value === '' ? undefined : Number(event.target.value),
            })
          }
        />
      </Field>
      <Field label="目标失败后">
        <select
          value={parallelBatch ? 'CONTINUE' : options.failurePolicy}
          disabled={disabled || parallelBatch}
          onChange={(event) =>
            onChange({
              ...options,
              failurePolicy: event.target.value as ExecutionOptions['failurePolicy'],
            })
          }
        >
          <option value="CONTINUE">继续其他目标</option>
          {!parallelBatch && <option value="STOP">停止剩余目标</option>}
        </select>
      </Field>
    </div>
  );
}
