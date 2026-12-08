import { useEffect, useState } from 'react';
import { api, message, post, useResource } from '../../../api';
import { useResourceRole } from '../../../ResourceCreateLink';
import { ErrorBanner, Field } from '../../../components';
import { artifactVerificationLabels, type Artifact } from '../../delivery/Delivery';
import type { ArtifactVerification } from '../../delivery/Delivery';

export type ChoicePage<T> = { items: T[]; nextCursor: string | null };

export function useChoicePage<T>(route: string, query: URLSearchParams | null) {
  const [text, setText] = useState('');
  const [search, setSearch] = useState('');
  const [position, setPosition] = useState<{ scope: string; cursors: string[] }>({
    scope: '',
    cursors: [],
  });
  const params = new URLSearchParams(query ?? {});
  if (search) params.set('q', search);
  params.set('limit', '30');
  const scope = params.toString();
  const cursors = position.scope === scope ? position.cursors : [];
  const cursor = cursors.at(-1);
  if (cursor) params.set('cursor', cursor);
  const page = useResource<ChoicePage<T>>(query ? route + '?' + params : null);
  return {
    ...page,
    text,
    setText,
    search: () => {
      setSearch(text.trim());
      setPosition({ scope: '', cursors: [] });
    },
    hasPrevious: cursors.length > 0,
    hasNext: Boolean(page.data?.nextCursor),
    previous: () => setPosition({ scope, cursors: cursors.slice(0, -1) }),
    next: () => {
      if (page.data?.nextCursor)
        setPosition({ scope, cursors: [...cursors, page.data.nextCursor] });
    },
  };
}

export function ChoicePageControls<T>({
  page,
  label = '查找版本或来源运行',
  disabled,
}: {
  page: ReturnType<typeof useChoicePage<T>>;
  label?: string;
  disabled?: boolean;
}) {
  return (
    <div className="workbench-actions">
      <Field label={label}>
        <input
          type="search"
          value={page.text}
          disabled={disabled}
          onChange={(e) => page.setText(e.target.value)}
          onKeyDown={(e) => {
            if (e.key === 'Enter' && !e.nativeEvent.isComposing) {
              e.preventDefault();
              page.search();
            }
          }}
        />
      </Field>
      <button
        type="button"
        className="button secondary small"
        disabled={disabled}
        onClick={page.search}
      >
        查找
      </button>
      {(page.hasPrevious || page.hasNext) && (
        <>
          <button
            type="button"
            className="button secondary small"
            disabled={disabled || page.loading || !page.hasPrevious}
            onClick={page.previous}
          >
            上一页
          </button>
          <button
            type="button"
            className="button secondary small"
            disabled={disabled || page.loading || !page.hasNext}
            onClick={page.next}
          >
            下一页
          </button>
        </>
      )}
    </div>
  );
}

// Hydrate pinned references separately from the visible search page (including retired versions).
export function usePinnedArtifacts(query: URLSearchParams, refs: string[], targetKey = '') {
  const scope = query.toString();
  const selected = JSON.stringify([...new Set(refs)].sort());
  const [data, setData] = useState<Artifact[]>([]);
  const [error, setError] = useState('');
  useEffect(() => {
    let active = true;
    setData([]);
    setError('');
    const ids: string[] = JSON.parse(selected);
    Promise.all(
      ids.map((ref) => {
        const params = new URLSearchParams(scope);
        const [logical, instance] = ref.split(':');
        params.set('recordId', instance ?? logical!);
        return api<Artifact[]>('/artifacts?' + params);
      }),
    )
      .then((rows) => {
        if (active) setData(rows.flat());
      })
      .catch((err: unknown) => {
        if (active) setError(message(err));
      });
    return () => {
      active = false;
    };
  }, [scope, selected, targetKey]);
  return { data, error };
}

export function ArtifactSelectionIssue({ item, error }: { item?: Artifact; error?: string }) {
  const verification = item?.verificationStatus;
  return (
    <>
      <ErrorBanner error={error} />
      {item && (
        <p className="field-note" role="status">
          {item.prunedAt != null || item.lifecycleState === 'DELETED'
            ? '已选产物已清理'
            : verification && !['NOT_CHECKED', 'AVAILABLE'].includes(verification)
              ? artifactVerificationLabels[verification]
              : '已选产物不满足本次执行条件'}
          {item.verificationReason && ' · ' + item.verificationReason}
        </p>
      )}
    </>
  );
}

export function SelectedArtifactCheck({
  projectId,
  instanceId,
  serverIds,
}: {
  projectId: string;
  instanceId: string;
  serverIds: string[];
}) {
  const role = useResourceRole();
  const targets = JSON.stringify([...new Set(serverIds)].sort());
  const [check, setCheck] = useState<{ status: ArtifactVerification; reason?: string }>();
  useEffect(() => {
    if (role !== 'ADMIN' && role !== 'OPERATOR') return;
    let current = true;
    setCheck(undefined);
    post<{ status: ArtifactVerification; reason?: string }>(
      '/artifacts/' + encodeURIComponent(instanceId) + '/check-selection',
      { projectId, serverIds: JSON.parse(targets) },
    )
      .then((result) => {
        if (current) setCheck(result);
      })
      .catch((err: unknown) => {
        if (current) setCheck({ status: 'UNVERIFIABLE', reason: message(err) });
      });
    return () => {
      current = false;
    };
  }, [role, projectId, instanceId, targets]);
  if (role !== 'ADMIN' && role !== 'OPERATOR') return null;
  return (
    <p className="field-note" role="status">
      {check
        ? '所选实例 · ' +
          artifactVerificationLabels[check.status] +
          (check.reason ? ' · ' + check.reason : '')
        : '正在核验所选实例…'}
    </p>
  );
}
