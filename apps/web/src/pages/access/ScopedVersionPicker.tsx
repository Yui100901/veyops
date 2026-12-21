import { useState } from 'react';
import { formatTime } from '../../api';
import { ErrorBanner, Field, Loading } from '../../components';
import { artifactVerificationLabels, type ArtifactVerification } from '../delivery/Delivery';
import { ResourceSelect } from '../execution-graph/editor/ExecutionGraphFields';
import { ChoicePageControls, useChoicePage } from '../execution-graph/run/ArtifactChoicePage';
import type { ArtifactInput, PublishedFlow } from './resource-access';

export type ScopedVersion = {
  id: string;
  runNumber?: number;
  runId?: string;
  name: string;
  flowName?: string;
  version?: number;
  createdAt: number;
  verification: ArtifactVerification;
  verifiedAt?: number;
  digest?: string;
  commitSha?: string;
  reason?: string;
  current: boolean;
  verified: boolean;
};
function title(item: ScopedVersion) {
  return [
    item.flowName || item.name,
    item.runNumber ? '#' + item.runNumber : item.runId?.slice(0, 8),
    item.version ? 'v' + item.version : '',
    formatTime(item.createdAt),
    item.digest?.slice(0, 14),
    item.current ? '当前在用' : '',
    item.verified ? '最近验证通过' : '',
  ]
    .filter(Boolean)
    .join(' · ');
}

export function VersionReceipt({ item }: { item: ScopedVersion }) {
  return (
    <div className="access-review">
      <strong>{title(item)}</strong>
      <div>
        {item.name} · {artifactVerificationLabels[item.verification] ?? '校验状态未知'}{' '}
        {item.verifiedAt && formatTime(item.verifiedAt)}
      </div>
      {item.commitSha && (
        <div>
          实际提交 · <code>{item.commitSha}</code>
        </div>
      )}
      {item.digest && (
        <div>
          摘要 · <code>{item.digest}</code>
        </div>
      )}
      {item.reason && <strong>{item.reason}</strong>}
    </div>
  );
}

export function ScopedVersionPicker({
  input,
  envId,
  flow,
  serverId,
  value,
  change,
  disabled,
  recovery,
  readOnly,
}: {
  input: ArtifactInput;
  envId: string;
  flow: PublishedFlow;
  serverId: string;
  value?: ScopedVersion;
  change: (item?: ScopedVersion) => void;
  disabled: boolean;
  recovery?: boolean;
  readOnly: boolean;
}) {
  const [filter, setFilter] = useState(recovery ? 'VERIFIED' : '');
  const page = useChoicePage<ScopedVersion>(
    '/access/artifacts',
    new URLSearchParams({
      environmentId: envId,
      flowId: flow.id,
      version: String(flow.version),
      serverId,
      parameterId: input.parameterId,
      filter,
    }),
  );
  const versions = page.data?.items ?? [];
  const choices = versions.filter((row) => !row.reason);
  if (value && !versions.some((row) => row.id === value.id)) choices.unshift(value);
  const unavailable = versions.filter((row) => row.reason);
  return (
    <fieldset className="access-versions">
      <legend>
        {input.name}{' '}
        {input.required ? '（必填）' : input.hasDefault ? '（可使用默认版本）' : '（按分支选择）'}
      </legend>
      <Field label="版本筛选">
        <select
          disabled={disabled || recovery}
          value={filter}
          onChange={(e) => setFilter(e.target.value)}
        >
          <option value="">全部授权版本</option>
          {!readOnly && <option value="AVAILABLE">可交付</option>}
          {input.parameterId !== 'workspaceArtifactId' && (
            <>
              <option value="CURRENT">当前在用</option>
              <option value="VERIFIED">最近验证通过</option>
            </>
          )}
        </select>
      </Field>
      <ChoicePageControls page={page} disabled={disabled} label="查找运行、提交或摘要" />
      <ErrorBanner error={page.error} retry={page.reload} />
      {page.loading && <Loading />}
      {!page.loading && !page.error && versions.length === 0 && <span>没有匹配的授权版本。</span>}
      {!readOnly && (
        <ResourceSelect
          label="交付版本"
          required={input.required || recovery}
          disabled={disabled || page.loading}
          options={choices.map((item) => ({ id: item.id, name: title(item) }))}
          empty={!recovery && input.hasDefault ? '使用入口默认版本' : '请选择版本'}
          value={value?.id}
          change={(id) => change(choices.find((item) => item.id === id))}
        />
      )}
      {value && <VersionReceipt item={value} />}
      {unavailable.length > 0 && (
        <details open={readOnly || choices.length === 0}>
          <summary>仅查看或不可用 · {unavailable.length}</summary>
          {unavailable.map((item) => (
            <VersionReceipt item={item} key={item.id} />
          ))}
        </details>
      )}
    </fieldset>
  );
}
