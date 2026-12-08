import { useId } from 'react';
import { formatTime } from '../../../api';
import { ErrorBanner, Field } from '../../../components';
import { artifactInstanceId, type Artifact } from '../../delivery/Delivery';

import {
  ArtifactSelectionIssue,
  ChoicePageControls,
  SelectedArtifactCheck,
  useChoicePage,
  usePinnedArtifacts,
} from './ArtifactChoicePage';

export function WorkspaceHistoryInput({
  projectId,
  projectName,
  serverIds = [],
  required = true,
  value,
  change,
}: {
  projectId: string;
  projectName: string;
  serverIds?: string[];
  required?: boolean;
  value: unknown;
  change: (id: string | undefined) => void;
}) {
  const query = new URLSearchParams({ projectId, kind: 'DIRECTORY' });
  const pinned = usePinnedArtifacts(query, typeof value === 'string' && value ? [value] : []);
  query.set('purpose', 'WORKSPACE');
  const candidates = useChoicePage<Artifact>('/artifacts/choices', query);
  const noteId = useId();
  const options = [
    ...new Map(
      [...(candidates.data?.items ?? []), ...pinned.data]
        .filter(({ workspaceReusable }) => workspaceReusable)
        .map((item) => [item.id, item]),
    ).values(),
  ];
  const selected = options.find((item) => artifactInstanceId(item) === value);
  const selectedSize = selected?.sizeBytes ?? selected?.physical?.sizeBytes;
  const missing = !options.length;
  return (
    <>
      <ChoicePageControls page={candidates} />
      <Field label="历史目录">
        <select
          aria-describedby={noteId}
          value={selected ? artifactInstanceId(selected) : ''}
          required={required}
          onChange={(event) => change(event.target.value || undefined)}
        >
          <option value="">{candidates.loading ? '正在读取目录…' : '选择历史目录'}</option>
          {options.map((item) => (
            <option value={artifactInstanceId(item)} key={artifactInstanceId(item)}>
              {[
                item.displayName ?? item.name ?? '工作区快照',
                projectName,
                [item.graphFlowName, item.graphRunId?.slice(0, 8)].filter(Boolean).join(' '),
                formatTime(item.createdAt),
                item.sourceCommit?.slice(0, 12),
              ]
                .filter(Boolean)
                .join(' · ')}
            </option>
          ))}
        </select>
      </Field>
      <div id={noteId} className="workspace-history-note field-note">
        {!candidates.loading && missing && !candidates.error && (
          <p>没有匹配的历史目录。可搜索其他来源运行，或先登记路径为「.」的目录产物。</p>
        )}
        {!candidates.loading && !missing && typeof value === 'string' && !selected && (
          <p>原先选择的目录已不可用，请重新选择。</p>
        )}
        {selected && (
          <p>
            {selected.downloadAvailable
              ? '已归档'
              : '服务器目录 · ' + (selected.serverName ?? selected.serverId ?? '目标端')}
            {selectedSize != null && ` · ${(selectedSize / 1024).toFixed(1)} KiB`}
            {selected.sources?.length
              ? ' · ' + selected.sources.map(({ commitSha }) => commitSha.slice(0, 12)).join('、')
              : ''}
          </p>
        )}
      </div>
      <ErrorBanner error={candidates.error} retry={candidates.reload} />
      {typeof value === 'string' && value && (
        <SelectedArtifactCheck projectId={projectId} instanceId={value} serverIds={serverIds} />
      )}
      <ArtifactSelectionIssue
        error={pinned.error}
        item={pinned.data.find((item) => item.id === value && !item.workspaceReusable)}
      />
    </>
  );
}
