import { useState } from 'react';
import { formatTime, message, post, useResource } from '../../api';
import { ErrorBanner, Section } from '../../components';
export interface ExternalJob {
  id: string;
  serviceId: string;
  name: string;
  cron: string;
  zone: string;
  grace: number;
  enabled: number;
  nextDue: number;
  pendingDeadline: number | null;
  lastReceived: number | null;
  lastSuccess: number | null;
  subscribed: boolean;
  hasToken: boolean;
  status: string | null;
}
const labels: Record<string, string> = {
  WAITING: '等待回执',
  SUCCESS: '按时成功',
  FAILED: '明确失败',
  MISSED: '逾期未报',
  RECOVERED: '补报恢复',
  PAUSED: '已暂停',
};
function stamp(t: number | null) {
  return t === null ? '—' : formatTime(t);
}
export function JobSummary({ j }: { j: ExternalJob }) {
  return (
    <p>
      <strong>{j.name}</strong> · {j.enabled ? labels[j.status ?? 'WAITING'] : '已暂停'}
      <br />
      最近回执 {stamp(j.lastReceived)} · 最近成功 {stamp(j.lastSuccess)}
      {Boolean(j.enabled) && (
        <>
          <br />
          下次应到 {stamp(j.nextDue)} · 最近截止{' '}
          {stamp(j.pendingDeadline ?? j.nextDue + j.grace * 60000)}
        </>
      )}
    </p>
  );
}
type Cycle = {
  due: number;
  deadline: number;
  state: string;
  abnormal_at: number | null;
  recovered_at: number | null;
};
type Receipt = {
  id: string;
  run_key: string | null;
  planned: number | null;
  due: number | null;
  received: number;
  result: string;
  summary: string;
};
function Examples({ id, token }: { id: string; token?: string }) {
  const [copied, setCopied] = useState(''),
    [error, setError] = useState('');
  const path = window.location.origin + '/api/v1/external-jobs/' + id + '/report';
  const cmd = (result: string) =>
    "curl --fail-with-body -X POST '" +
    path +
    '\' -H \'Content-Type: application/json\' -H "X-Veyops-Job-Token: $VEYOPS_JOB_TOKEN" --data "{\\"result\\":\\"' +
    result +
    '\\",\\"runId\\":\\"$RUN_ID\\",\\"plannedAt\\":$PLANNED_AT_MS}"';
  async function copy(key: string, value: string) {
    try {
      await navigator.clipboard.writeText(value);
      setCopied(key);
      setError('');
    } catch {
      setError('请选中下方文本手动复制。');
    }
  }
  return (
    <details open={token ? true : undefined}>
      <summary>回执凭据与调用示例</summary>
      {token && (
        <p>
          本次签发的凭据仅显示一次。<code>{token}</code>{' '}
          <button onClick={() => void copy('凭据', token)}>复制凭据</button>
        </p>
      )}
      <p>
        将凭据保存在脚本的 VEYOPS_JOB_TOKEN 环境变量中。RUN_ID
        标识一次运行，重试发送时保持相同，补跑请使用新值。PLANNED_AT_MS 为该次计划完成时间的 Unix
        毫秒值。
      </p>
      {['SUCCESS', 'FAILED'].map((r) => (
        <div key={r}>
          <pre>{cmd(r)}</pre>
          <button onClick={() => void copy(r, cmd(r))}>
            复制{r === 'SUCCESS' ? '成功' : '失败'}示例
          </button>
        </div>
      ))}
      <span role="status">{error || (copied ? '已复制 ' + copied : '')}</span>
    </details>
  );
}
function JobDetail({
  j,
  canEdit,
  token,
  setToken,
  reload,
}: {
  j: ExternalJob;
  canEdit: boolean;
  token?: string;
  setToken: (t?: string) => void;
  reload: () => Promise<void>;
}) {
  const base = '/external-jobs/' + j.id,
    h = useResource<{ cycles: Cycle[]; receipts: Receipt[] }>(base + '/history', 15000);
  const [error, setError] = useState(''),
    [busy, setBusy] = useState(false),
    [pending, setPending] = useState(''),
    [selected, setSelected] = useState<Record<string, string>>({});
  async function send(path: string, data: object, action = '') {
    setBusy(true);
    setError('');
    try {
      const result = await post<{ token?: string }>(base + path, data);
      if (action === 'rotate' || action === 'revoke') setToken(result.token);
      setPending('');
      await Promise.all([reload(), h.reload()]);
    } catch (e) {
      setError(message(e));
    } finally {
      setBusy(false);
    }
  }
  return (
    <section>
      <JobSummary j={j} />
      <p>
        {j.cron} · {j.zone} · 宽限 {j.grace} 分钟 · 凭据{j.hasToken ? '有效' : '已撤销'}
      </p>
      <fieldset disabled={busy}>
        <legend>作业设置</legend>
        <button onClick={() => void send('/subscription', { enabled: !j.subscribed })}>
          {j.subscribed ? '取消我的订阅' : '订阅站内提醒'}
        </button>
        {canEdit && (
          <>
            <button
              onClick={() => void send('/control', { action: j.enabled ? 'pause' : 'resume' })}
            >
              {j.enabled ? '暂停监测' : '恢复监测'}
            </button>
            <button onClick={() => setPending('rotate')}>轮换凭据</button>
            {Boolean(j.hasToken) && <button onClick={() => setPending('revoke')}>撤销凭据</button>}
            {pending && (
              <p>
                原凭据将立即失效。
                <button onClick={() => void send('/control', { action: pending }, pending)}>
                  确认{pending === 'rotate' ? '轮换' : '撤销'}
                </button>
                <button onClick={() => setPending('')}>取消</button>
              </p>
            )}
          </>
        )}
      </fieldset>
      <Examples key={token ?? 'saved'} id={j.id} token={token} />
      <ErrorBanner error={error || h.error} retry={h.reload} />
      {h.data && (
        <>
          <h4>最近周期</h4>
          {h.data.cycles.length ? (
            <div className="table-scroll">
              <table>
                <thead>
                  <tr>
                    <th>应到</th>
                    <th>截止</th>
                    <th>状态</th>
                    <th>首次异常</th>
                    <th>恢复</th>
                  </tr>
                </thead>
                <tbody>
                  {h.data.cycles.map((c) => (
                    <tr key={c.due}>
                      <td>{stamp(c.due)}</td>
                      <td>{stamp(c.deadline)}</td>
                      <td>{labels[c.state]}</td>
                      <td>{stamp(c.abnormal_at)}</td>
                      <td>{stamp(c.recovered_at)}</td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          ) : (
            <p>尚未到达首个周期。</p>
          )}
          <h4>最近回执</h4>
          {h.data.receipts.map((r) => (
            <div key={r.id}>
              <p>
                {stamp(r.received)} · {r.result === 'SUCCESS' ? '成功' : '失败'} ·{' '}
                {r.run_key ?? '未传运行标识'} · {r.due ? '所属周期 ' + stamp(r.due) : '待关联'}{' '}
                {r.summary}
              </p>
              {r.due === null && canEdit && Boolean(j.enabled) && (
                <>
                  <select
                    aria-label="归入周期"
                    value={selected[r.id] ?? ''}
                    onChange={(e) => setSelected({ ...selected, [r.id]: e.target.value })}
                  >
                    <option value="">选择所属周期</option>
                    {h
                      .data!.cycles.filter(
                        (c) => c.state !== 'PAUSED' && (r.planned === null || r.planned === c.due),
                      )
                      .map((c) => (
                        <option key={c.due} value={c.due}>
                          {stamp(c.due)}
                        </option>
                      ))}
                  </select>
                  <button
                    disabled={busy || !selected[r.id]}
                    onClick={() =>
                      void send('/receipts/' + r.id + '/assign', {
                        plannedAt: Number(selected[r.id]),
                      })
                    }
                  >
                    确认关联
                  </button>
                </>
              )}
            </div>
          ))}
          {!h.data.receipts.length && <p>尚无回执。</p>}
        </>
      )}
    </section>
  );
}
export function ExternalJobs({
  projectId,
  serviceId,
  canEdit,
  back,
}: {
  projectId: string;
  serviceId: string;
  canEdit: boolean;
  back: string;
}) {
  const list = useResource<ExternalJob[]>('/projects/' + projectId + '/external-jobs', 15000);
  const [name, setName] = useState(''),
    [cron, setCron] = useState('0 2 * * *'),
    [zone, setZone] = useState(Intl.DateTimeFormat().resolvedOptions().timeZone),
    [grace, setGrace] = useState(30),
    [subscribe, setSubscribe] = useState(true),
    [preview, setPreview] = useState<number[]>([]),
    [error, setError] = useState(''),
    [busy, setBusy] = useState(false),
    [selection, setSelection] = useState(
      () => new URLSearchParams(window.location.hash.split('?')[1]).get('job') ?? '',
    ),
    [key, setKey] = useState<{ id: string; token: string }>();
  const jobs = list.data?.filter((j) => j.serviceId === serviceId) ?? [],
    selected = jobs.find((j) => j.id === (selection || jobs[0]?.id));
  async function save(create: boolean) {
    setBusy(true);
    setError('');
    try {
      if (!create)
        setPreview(await post<number[]>('/external-jobs/preview', { cron, timeZone: zone }));
      else {
        const r = await post<{ id: string; token: string }>(
          '/services/' + serviceId + '/external-jobs',
          { name, cron, timeZone: zone, graceMinutes: grace, subscribe },
        );
        setKey(r);
        setSelection(r.id);
        setName('');
        setPreview([]);
        await list.reload();
      }
    } catch (e) {
      setError(message(e));
    } finally {
      setBusy(false);
    }
  }
  return (
    <Section title="外部定时作业" action={<a href={back}>返回服务</a>}>
      <ErrorBanner error={error || list.error} retry={list.reload} />
      {canEdit && (
        <details>
          <summary>登记外部作业</summary>
          <fieldset disabled={busy}>
            <legend>预期完成时间</legend>
            <div className="form-grid">
              <label>
                名称
                <input maxLength={120} value={name} onChange={(e) => setName(e.target.value)} />
              </label>
              <label>
                五段 Cron
                <input
                  value={cron}
                  onChange={(e) => {
                    setCron(e.target.value);
                    setPreview([]);
                  }}
                />
              </label>
              <label>
                IANA 时区
                <input
                  value={zone}
                  onChange={(e) => {
                    setZone(e.target.value);
                    setPreview([]);
                  }}
                />
              </label>
              <label>
                宽限分钟
                <input
                  type="number"
                  min={0}
                  max={10080}
                  value={grace}
                  onChange={(e) => setGrace(Number(e.target.value))}
                />
              </label>
            </div>
            <label>
              <input
                type="checkbox"
                checked={subscribe}
                onChange={(e) => setSubscribe(e.target.checked)}
              />
              订阅站内提醒
            </label>
            <button onClick={() => void save(false)}>预览最近三次</button>
            {preview.length > 0 && (
              <p>
                {preview
                  .map((t) =>
                    new Intl.DateTimeFormat('zh-CN', {
                      timeZone: zone,
                      dateStyle: 'medium',
                      timeStyle: 'short',
                    }).format(t),
                  )
                  .join('、')}
                （{zone}）
              </p>
            )}
            <button disabled={!preview.length || !name.trim()} onClick={() => void save(true)}>
              登记并签发凭据
            </button>
          </fieldset>
        </details>
      )}
      {!jobs.length && list.data && <p>该服务尚未登记外部作业。</p>}
      {jobs.length > 0 && (
        <label>
          查看作业
          <select
            value={selected?.id ?? ''}
            onChange={(e) => {
              setSelection(e.target.value);
              setKey(undefined);
            }}
          >
            {jobs.map((j) => (
              <option key={j.id} value={j.id}>
                {j.name}
              </option>
            ))}
          </select>
        </label>
      )}
      {selected && (
        <JobDetail
          key={selected.id}
          j={selected}
          canEdit={canEdit}
          token={key?.id === selected.id ? key.token : undefined}
          setToken={(token) => setKey(token ? { id: selected.id, token } : undefined)}
          reload={list.reload}
        />
      )}
    </Section>
  );
}
