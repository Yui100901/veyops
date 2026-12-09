import { useState } from 'react';
import { formatTime, message, post, useResource } from '../../api';
import { ErrorBanner } from '../../components';
type History = {
  revision: number;
  action: string;
  actor: string;
  previous_owner: string | null;
  next_owner: string | null;
  note: string;
  task_id: string | null;
  at: number;
};
type Case = {
  revision: number;
  owner: string | null;
  state: string;
  recoveredAt: number | null;
  reviewedAt: number | null;
  canManage: boolean;
  history: History[];
};
const actions: Record<string, string> = {
  CLAIM: '认领',
  TRANSFER: '交接',
  NOTE: '备注',
  REVIEW: '复核',
};
export function IncidentCollaboration({ id, canEdit }: { id: string; canEdit: boolean }) {
  const path = '/service-monitor-events/' + id + '/collaboration',
    result = useResource<Case | null>(path, 15000);
  const [note, setNote] = useState(''),
    [task, setTask] = useState(''),
    [owner, setOwner] = useState(''),
    [busy, setBusy] = useState(false),
    [error, setError] = useState('');
  const row = result.data,
    editing = canEdit && row && !row.reviewedAt;
  const members = useResource<{ id: string; username: string }[]>(
    editing && row.canManage ? '/incident-members' : null,
  );
  async function change(action: string) {
    if (!row) return;
    setBusy(true);
    setError('');
    try {
      await post(path, {
        revision: row.revision,
        action,
        note: note.trim(),
        taskId: task.trim() || undefined,
        owner: action === 'TRANSFER' ? owner : undefined,
      });
      setNote('');
      setTask('');
      setOwner('');
    } catch (e) {
      setError(message(e));
    } finally {
      await result.reload();
      setBusy(false);
    }
  }
  if (!row && !result.error) return null;
  return (
    <section aria-label="告警协作">
      <h3>告警协作</h3>
      <ErrorBanner error={error || result.error || members.error} />
      {row && (
        <>
          <p>
            {row.state} · 负责人 {row.owner ?? '待认领'}
            {row.recoveredAt ? ' · 观测恢复 ' + formatTime(row.recoveredAt) : ''}
          </p>
          {editing && (
            <fieldset disabled={busy}>
              <legend>处理故障</legend>
              {!row.owner && (
                <button type="button" onClick={() => void change('CLAIM')}>
                  认领故障
                </button>
              )}
              {row.canManage && (
                <>
                  <label>
                    处理或交接说明
                    <textarea
                      value={note}
                      maxLength={500}
                      onChange={(e) => setNote(e.target.value)}
                    />
                  </label>
                  <label>
                    关联任务 ID
                    <input value={task} onChange={(e) => setTask(e.target.value)} />
                  </label>
                  <button
                    type="button"
                    disabled={!note.trim() && !task.trim()}
                    onClick={() => void change('NOTE')}
                  >
                    保存处理记录
                  </button>
                  <label>
                    交接给
                    <select value={owner} onChange={(e) => setOwner(e.target.value)}>
                      <option value="">选择接手人</option>
                      {members.data
                        ?.filter((m) => m.username !== row.owner)
                        .map((m) => (
                          <option key={m.id} value={m.id}>
                            {m.username}
                          </option>
                        ))}
                    </select>
                  </label>
                  <button
                    type="button"
                    disabled={!owner || !note.trim()}
                    onClick={() => void change('TRANSFER')}
                  >
                    确认交接
                  </button>
                  {row.recoveredAt && (
                    <button type="button" onClick={() => void change('REVIEW')}>
                      确认已恢复
                    </button>
                  )}
                </>
              )}
            </fieldset>
          )}
          {row.history.length > 0 && (
            <ol>
              {row.history.map((h) => (
                <li key={h.revision}>
                  {formatTime(h.at)} · {h.actor} · {actions[h.action]}{' '}
                  {h.action === 'TRANSFER' && (
                    <>
                      {h.previous_owner ?? '待认领'} → {h.next_owner}
                    </>
                  )}
                  {h.note && <p>{h.note}</p>}
                  {h.task_id && <a href={'#/tasks/' + h.task_id}>查看关联任务</a>}
                </li>
              ))}
            </ol>
          )}
        </>
      )}
    </section>
  );
}
