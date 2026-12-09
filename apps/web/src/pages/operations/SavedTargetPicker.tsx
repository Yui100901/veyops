import type { ComponentProps } from 'react';
import { useResource } from '../../api';
import { ErrorBanner } from '../../components';
import { BatchTargetPicker } from './CompactTargetPicker';

export type TargetMember = { id: string; name: string; host: string };
export interface SavedTarget {
  id: string;
  name: string;
  revision: number;
  createdBy: string;
  tags: string[];
  includeServerIds: string[];
  excludeServerIds: string[];
}
export interface SavedTargetDelta {
  id: string;
  name: string;
  confirmedAt: number | null;
  added: TargetMember[];
  removed: TargetMember[];
}

export function SavedTargetPicker(props: ComponentProps<typeof BatchTargetPicker>) {
  const saved = useResource<SavedTarget[]>('/saved-targets');
  const id = props.selection.savedTargetId;
  return (
    <div className="form-stack">
      {(Boolean(saved.data?.length) || id) && (
        <select
          aria-label="目标选择方式"
          disabled={props.disabled}
          value={id ?? ''}
          onChange={(event) =>
            props.onChange(event.target.value ? { savedTargetId: event.target.value } : {})
          }
        >
          <option value="">手动选择服务器或分组</option>
          {id && !saved.data?.some((target) => target.id === id) && (
            <option value={id}>{saved.loading ? '正在读取常用目标…' : '原常用目标已不可用'}</option>
          )}
          <optgroup label="常用目标">
            {saved.data?.map((target) => (
              <option key={target.id} value={target.id}>
                {target.name}
              </option>
            ))}
          </optgroup>
        </select>
      )}
      {!id && <BatchTargetPicker {...props} />}
      <ErrorBanner error={saved.error} retry={saved.reload} />
    </div>
  );
}

export function SavedTargetChanges({ savedTarget }: { savedTarget?: SavedTargetDelta }) {
  if (!savedTarget) return null;
  const { name, confirmedAt, added, removed } = savedTarget;
  if (confirmedAt === null)
    return <p className="field-note">「{name}」首次确认，本次名单将作为比较基准。</p>;
  if (!added.length && !removed.length)
    return <p className="field-note">「{name}」的成员与上次确认一致。</p>;
  return (
    <div className="command-target-changes" role="status">
      <strong>「{name}」与上次确认相比</strong>
      {added.length > 0 && (
        <p>
          新增 {added.length} 台 ·{' '}
          {added.map((item) => item.name + ' (' + item.host + ')').join('、')}
        </p>
      )}
      {removed.length > 0 && (
        <p>
          移除 {removed.length} 台 ·{' '}
          {removed.map((item) => item.name + ' (' + item.host + ')').join('、')}
        </p>
      )}
    </div>
  );
}
