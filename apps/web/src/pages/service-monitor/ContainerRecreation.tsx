import { useState } from 'react';
import { ErrorBanner, Field, Modal } from '../../components';
import { message, post, useResource } from '../../api';
type Receipt = {
  id: string;
  status: string;
  step: string;
  candidateId: string | null;
  backupName: string;
  candidateName: string;
  message: string;
  canRecover: boolean;
  summary: {
    name: string;
    originalId: string;
    originalImage: string;
    targetImage: string;
    wasRunning: boolean;
    ports: string[];
    mounts: { type: string; target: string; name: string | null; writable: boolean }[];
    networks: string[];
  };
};
const states: Record<string, string> = {
  PREVIEW: '待确认',
  RUNNING: '正在重建',
  SUCCEEDED: '重建成功',
  RESTORING: '正在恢复',
  RESTORED: '已恢复',
  NEEDS_RECOVERY: '需要恢复',
  FAILED: '重建失败',
};
const evidence: Record<string, string> = {
  STOPPED: '候选保持停止',
  HEALTHY: '候选已通过 Docker 健康检查',
  RUNNING: '候选连续运行检查通过',
  RESTORED_RUNNING: '旧容器已恢复运行',
  RESTORED_STOPPED: '旧容器已恢复停止状态',
  UNCHANGED: '旧容器未切换',
};
function Result({ r }: { r: Receipt }) {
  return (
    <div>
      <strong>{states[r.status]}</strong>
      <p>
        {r.message
          .split(' · ')
          .map((v) => evidence[v] ?? v)
          .join(' · ')}
      </p>
      <dl className="image-properties">
        <div>
          <dt>原容器</dt>
          <dd>
            <code>{r.summary.originalId}</code>
          </dd>
        </div>
        {(r.candidateId || r.status === 'NEEDS_RECOVERY') && (
          <div>
            <dt>候选容器</dt>
            <dd>
              <code>{r.candidateId ?? r.candidateName}</code>
            </dd>
          </div>
        )}
        {['SUCCEEDED', 'NEEDS_RECOVERY', 'RESTORING', 'RUNNING'].includes(r.status) && (
          <div>
            <dt>旧容器保留名</dt>
            <dd>
              <code>{r.backupName}</code>
            </dd>
          </div>
        )}
      </dl>
      {r.status === 'NEEDS_RECOVERY' && (
        <p>连接原服务器，核对上述容器 ID、名称和端口占用。处理冲突后可从重建记录再次恢复。</p>
      )}
    </div>
  );
}
export function RecreationDialog({
  host,
  item,
  close,
}: {
  host: string;
  item: { id: string; name: string };
  close: () => void;
}) {
  const base = '/servers/' + host + '/container-recreations';
  const [change, setChange] = useState(false),
    [ref, setRef] = useState(''),
    [data, setData] = useState<Receipt>(),
    [error, setError] = useState(''),
    [busy, setBusy] = useState(false);
  const active = data?.status === 'RUNNING' || data?.status === 'RESTORING';
  const history = useResource<Receipt[]>(active ? base : null, 3_000, (rows) =>
    rows.some((row) => row.id === data?.id && !['RUNNING', 'RESTORING'].includes(row.status)),
  );
  const latest = history.data?.find((row) => row.id === data?.id) ?? data;
  async function submit(confirm: boolean) {
    setBusy(true);
    setError('');
    try {
      setData(
        await post<Receipt>(
          confirm ? base + '/' + data!.id + '/execute' : base + '/preview',
          confirm ? {} : { containerId: item.id, ...(change && { image: ref.trim() }) },
        ),
      );
    } catch (e) {
      setError(message(e) + (confirm ? '。如已发送确认，可在重建记录中核对。' : ''));
    } finally {
      setBusy(false);
    }
  }
  return (
    <Modal wide title={'重建容器 · ' + item.name} onClose={close} busy={busy}>
      <div className="form-body">
        <ErrorBanner error={error || (active ? history.error : '')} />
        {!data ? (
          <>
            <Field label="镜像">
              <select
                value={change ? 'change' : 'keep'}
                onChange={(e) => setChange(e.target.value === 'change')}
              >
                <option value="keep">沿用当前镜像</option>
                <option value="change">指定本机镜像 ID 或 digest</option>
              </select>
            </Field>
            {change && (
              <Field label="不可变镜像引用">
                <input
                  value={ref}
                  onChange={(e) => setRef(e.target.value)}
                  placeholder="sha256:… 或 registry/team/app@sha256:…"
                />
              </Field>
            )}
            <button
              className="button primary"
              disabled={busy || (change && !ref.trim())}
              onClick={() => void submit(false)}
            >
              预览重建
            </button>
          </>
        ) : data.status === 'PREVIEW' ? (
          <>
            <dl className="image-properties">
              <div>
                <dt>原镜像</dt>
                <dd>
                  <code>{data.summary.originalImage}</code>
                </dd>
              </div>
              <div>
                <dt>目标镜像</dt>
                <dd>
                  <code>{data.summary.targetImage}</code>
                </dd>
              </div>
              <div>
                <dt>端口</dt>
                <dd>{data.summary.ports.join('、') || '无发布端口'}</dd>
              </div>
              <div>
                <dt>网络</dt>
                <dd>{data.summary.networks.join('、') || '无'}</dd>
              </div>
              <div>
                <dt>挂载</dt>
                <dd>
                  {data.summary.mounts.map((m) => (
                    <div key={m.target}>
                      {m.name ?? m.type} → {m.target}（{m.writable ? '读写' : '只读'}）
                    </div>
                  ))}
                  {!data.summary.mounts.length && '无'}
                </dd>
              </div>
            </dl>
            <p>
              {data.summary.wasRunning
                ? '切换会短暂中断服务。有健康检查的候选最多等待 60 秒，无健康检查时连续检查运行状态。'
                : '原容器已停止，候选也会保持停止。'}{' '}
              成功后保留停止态旧容器；失败时恢复旧名称和运行状态。候选使用新的容器可写层，卷和绑定挂载沿用原数据，其中的业务写入无法回退。
            </p>
            <div className="workbench-actions">
              <button
                className="button secondary"
                disabled={busy}
                onClick={() => setData(undefined)}
              >
                修改选择
              </button>
              <button className="button primary" disabled={busy} onClick={() => void submit(true)}>
                {busy ? '正在重建…' : '确认重建'}
              </button>
            </div>
          </>
        ) : (
          <Result r={latest ?? data} />
        )}
      </div>
    </Modal>
  );
}
export function RecreationHistory({ host, close }: { host: string; close: () => void }) {
  const base = '/servers/' + host + '/container-recreations',
    rows = useResource<Receipt[]>(base, 3_000, (items) =>
      items.every((r) => r.status !== 'RESTORING' && r.status !== 'RUNNING'),
    );
  const [busy, setBusy] = useState(false),
    [error, setError] = useState('');
  async function recover(id: string) {
    setBusy(true);
    setError('');
    try {
      await post(base + '/' + id + '/recover');
      await rows.reload();
    } catch (e) {
      setError(message(e));
    } finally {
      setBusy(false);
    }
  }
  return (
    <Modal wide title="容器重建记录" onClose={close} busy={busy}>
      <div className="form-body">
        <ErrorBanner error={error || rows.error} />
        <button className="button secondary" disabled={busy || rows.loading} onClick={rows.reload}>
          刷新记录
        </button>
        {rows.data?.length === 0 && <p>暂无重建记录。</p>}
        {rows.data?.map((r) => (
          <details key={r.id}>
            <summary>
              {r.summary.name} · {states[r.status]}
            </summary>
            <Result r={r} />
            {r.canRecover && (
              <button
                className="button secondary"
                disabled={busy}
                onClick={() => void recover(r.id)}
              >
                恢复原容器
              </button>
            )}
          </details>
        ))}
      </div>
    </Modal>
  );
}
