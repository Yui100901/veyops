import { useState } from 'react';
import { api, message, useResource } from '../../api';
import { ErrorBanner, Field, Loading, Section } from '../../components';

const modes = { FAILURE: '仅失败', RECOVERY: '失败与恢复', ALL: '全部终态' } as const;
type Subscription = { projectId: string; flowId?: string; mode: keyof typeof modes };
export type FlowPreferences = {
  projects: { id: string; name: string; flows: { id: string; name: string }[] }[];
  subscriptions: Subscription[];
};

const path = '/notifications/flows';
export function FlowSubscriptions() {
  const choices = useResource<FlowPreferences>(path);
  const [projectId, setProject] = useState('');
  const [flowId, setFlow] = useState('');
  const [mode, setMode] = useState<Subscription['mode']>('RECOVERY');
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  const [feedback, setFeedback] = useState('');
  const projects = choices.error ? [] : (choices.data?.projects ?? []);
  const entries = choices.error ? [] : (choices.data?.subscriptions ?? []);
  const current = projects.find((p) => p.id === projectId);
  const matches = (s: Subscription) => s.projectId === projectId && (s.flowId ?? '') === flowId;
  const exists = entries.some(matches);

  async function save(next: Subscription[], result: string) {
    setBusy(true);
    setError('');
    setFeedback('');
    try {
      const updated = await api<FlowPreferences>(path, {
        method: 'PUT',
        body: JSON.stringify({
          subscriptions: next.map(({ projectId, flowId, mode }) => ({ projectId, flowId, mode })),
        }),
      });
      choices.setData(updated);
      setFeedback(result);
    } catch (err) {
      setError(message(err));
    } finally {
      setBusy(false);
    }
  }

  return (
    <Section
      title="执行链站内通知"
      subtitle="选择项目或单独的入口。入口设置优先，默认不订阅。仅站内提醒，不发送邮件。"
    >
      <ErrorBanner error={choices.error || error} retry={choices.reload} />
      {choices.loading ? (
        <Loading />
      ) : !projects.length ? (
        <p className="form-body">暂无有权订阅的已发布入口。</p>
      ) : (
        <>
          <form
            className="form-body notification-settings-form"
            onSubmit={(e) => {
              e.preventDefault();
              if (!current || busy) return;
              void save(
                [...entries.filter((s) => !matches(s)), { projectId, flowId, mode }],
                '已保存执行链订阅。',
              );
            }}
          >
            <div className="form-grid">
              <Field label="订阅项目">
                <select
                  required
                  value={projectId}
                  onChange={(e) => {
                    setProject(e.target.value);
                    setFlow('');
                  }}
                >
                  <option value="">选择项目</option>
                  {projects.map((p) => (
                    <option key={p.id} value={p.id}>
                      {p.name}
                    </option>
                  ))}
                </select>
              </Field>
              <Field label="执行链入口">
                <select
                  disabled={!current}
                  value={flowId}
                  onChange={(e) => setFlow(e.target.value)}
                >
                  <option value="">全部入口</option>
                  {current?.flows.map((f) => (
                    <option key={f.id} value={f.id}>
                      {f.name}
                    </option>
                  ))}
                </select>
              </Field>
              <Field label="提醒方式">
                <select
                  value={mode}
                  onChange={(e) => setMode(e.target.value as Subscription['mode'])}
                >
                  {Object.entries(modes).map(([id, s]) => (
                    <option key={id} value={id}>
                      {s}
                    </option>
                  ))}
                </select>
              </Field>
            </div>
            <small className="field-note">
              超时、待核查和部分失败均按失败提醒。恢复要求同一目标此前有失败记录，取消仅在全部终态中提醒。
            </small>
            <div className="heading-actions">
              <button type="submit" className="button primary small" disabled={busy || !current}>
                {exists ? '更新订阅' : '添加订阅'}
              </button>
              {feedback && <span role="status">{feedback}</span>}
            </div>
          </form>
          {entries.length > 0 && (
            <ul className="delivery-notices">
              {entries.map((s) => {
                const project = projects.find((p) => p.id === s.projectId);
                const flow = project?.flows.find((f) => f.id === s.flowId);
                return (
                  <li key={s.projectId + '/' + (s.flowId ?? '')} className="delivery-notice-top">
                    <strong>
                      {project?.name} · {flow?.name ?? '全部入口'}
                    </strong>
                    <div className="heading-actions">
                      <span>{modes[s.mode]}</span>
                      <button
                        type="button"
                        className="text-button"
                        disabled={busy}
                        onClick={() => {
                          setProject(s.projectId);
                          setFlow(s.flowId ?? '');
                          setMode(s.mode);
                          setFeedback('');
                        }}
                      >
                        修改
                      </button>
                      <button
                        type="button"
                        className="text-button"
                        disabled={busy}
                        onClick={() =>
                          void save(
                            entries.filter((item) => item !== s),
                            '已取消该项订阅。',
                          )
                        }
                      >
                        取消订阅
                      </button>
                    </div>
                  </li>
                );
              })}
            </ul>
          )}
        </>
      )}
    </Section>
  );
}
