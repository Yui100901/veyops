import { useState } from 'react';
import { formatTime, message, post, terminalExecution, useResource } from '../../../api';
import { Confirm, ErrorBanner, Loading, RefreshButton, Section, Status } from '../../../components';

export const batchHref = (project: string, batch: string) =>
  '#/projects/' +
  encodeURIComponent(project) +
  '/execution-graph?pane=history&batch=' +
  encodeURIComponent(batch);
interface Member {
  flowId: string;
  triggerType: string;
  id: string;
  serverId: string;
  serverName: string | null;
  attempt: number;
  flowName: string;
  status: string;
  commits: string[];
  inputs: { id: string; name: string; sourceRunId?: string | null }[];
  outputs: { id: string; name: string | null }[];
}
export function ReleaseBatch({
  projectId,
  id,
  canRun,
  manualIds,
}: {
  projectId: string;
  id: string;
  canRun: boolean;
  manualIds: ReadonlySet<string>;
}) {
  const path = '/projects/' + projectId + '/execution-graph/batches/' + id;
  const batch = useResource<{ members: Member[]; createdAt: number }>(path, 3000, (v) =>
    v.members.every(terminalExecution),
  );
  const [pending, setPending] = useState<{ member: Member; hash: string }>();
  const [busy, setBusy] = useState(false),
    [error, setError] = useState('');
  async function retry(member: Member, hash?: string) {
    setBusy(true);
    setError('');
    const endpoint = path + '/members/' + member.id;
    try {
      if (hash) {
        await post(endpoint + '/retry', { expectedConfigurationHash: hash });
        setPending(undefined);
        await batch.reload();
      } else {
        const v = await post<{ configurationHash: string }>(endpoint + '/preview-retry', {});
        setPending({ member, hash: v.configurationHash });
      }
    } catch (e) {
      setError(message(e));
    } finally {
      setBusy(false);
    }
  }
  const rows = batch.data?.members ?? [];
  const runHref = (run: string) => '#/projects/' + projectId + '/execution-graph?run=' + run;
  return (
    <Section
      title={'发布批次' + (rows[0] ? ' · ' + rows[0].flowName : '')}
      subtitle={batch.data && formatTime(batch.data.createdAt)}
      action={<RefreshButton onClick={batch.reload} />}
    >
      <ErrorBanner error={error || batch.error} />
      {batch.loading ? (
        <Loading />
      ) : (
        <div className="table-scroll">
          <table>
            <thead>
              <tr>
                <th>服务器</th>
                <th>尝试</th>
                <th>状态</th>
                <th>源码与产物</th>
                <th>操作</th>
              </tr>
            </thead>
            <tbody>
              {rows.map((m) => (
                <tr key={m.id}>
                  <td>{m.serverName ?? m.serverId}</td>
                  <td>第 {m.attempt} 次</td>
                  <td>
                    <Status value={m.status} />
                  </td>
                  <td>
                    {m.commits.map((sha, i) => (
                      <code title={sha} key={i}>
                        {sha?.slice(0, 12)}{' '}
                      </code>
                    ))}
                    {m.inputs.map((a, i) => (
                      <div key={i}>
                        输入 · {a.name} · <code title={a.id}>{a.id.slice(0, 8)}</code>{' '}
                        {a.sourceRunId && (
                          <a className="text-link" href={runHref(a.sourceRunId)}>
                            来源运行
                          </a>
                        )}
                      </div>
                    ))}
                    {m.outputs.map((a) => (
                      <div key={a.id}>
                        产出 · {a.name} · <code title={a.id}>{a.id.slice(0, 8)}</code>
                      </div>
                    ))}
                    {!m.inputs.length && !m.outputs.length && !m.commits.length ? '—' : null}
                  </td>
                  <td>
                    <a className="text-link" href={runHref(m.id)}>
                      运行与日志
                    </a>
                    {canRun &&
                      manualIds.has(m.flowId) &&
                      m.triggerType === 'MANUAL' &&
                      ['FAILED', 'PARTIAL_FAILED'].includes(m.status) &&
                      !rows.some((r) => r.serverId === m.serverId && r.attempt > m.attempt) && (
                        <button
                          type="button"
                          disabled={busy}
                          className="button secondary small"
                          onClick={() => void retry(m)}
                        >
                          仅重试该机
                        </button>
                      )}
                    {['NEEDS_ATTENTION', 'TIMED_OUT'].includes(m.status) && (
                      <small>请先核对该机运行结果</small>
                    )}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
      {pending && (
        <Confirm
          title="重试失败目标"
          description={
            '在 ' + (pending.member.serverName ?? pending.member.serverId) + ' 上重新执行该版本？'
          }
          label="确认重试"
          onClose={() => setPending(undefined)}
          onConfirm={() => void retry(pending.member, pending.hash)}
          busy={busy}
          error={error}
        />
      )}
    </Section>
  );
}
