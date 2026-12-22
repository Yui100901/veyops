import { useState, type FormEvent } from 'react';
import { ArrowUpRight } from 'lucide-react';
import { ApiError, message, post } from '../../api';
import { ErrorBanner, Modal } from '../../components';
import { refreshModules } from '../../modules';
import { changing, detailLink, kinds, label, names, type Impact, type Management } from './model';

const pageSize = 12;

function Objects({ impact, data }: { impact: Impact; data: Management }) {
  const [kind, filter] = useState('');
  const [query, search] = useState('');
  const [page, move] = useState(0);
  const projects = new Map(
    impact.items.filter((e) => e.kind === 'PROJECT').map((e) => [e.id, e.name]),
  );
  const rows = impact.items.filter(
    (e) =>
      (!kind || e.kind === kind) &&
      [e.name, e.id, projects.get(e.projectId ?? '')].some((s) =>
        s?.toLowerCase().includes(query.trim().toLowerCase()),
      ),
  );
  if (!impact.items.length) return <p>未发现受影响的业务对象。</p>;
  return (
    <section className="mod-objects" aria-label="影响清单">
      <div className="mod-fields">
        <input
          aria-label="搜索影响清单"
          type="search"
          placeholder="查找名称、项目或 ID"
          value={query}
          onChange={(e) => {
            search(e.target.value);
            move(0);
          }}
        />
        <select
          aria-label="对象类型"
          value={kind}
          onChange={(e) => {
            filter(e.target.value);
            move(0);
          }}
        >
          <option value="">全部对象（{impact.items.length}）</option>
          {Object.entries(impact.counts).map(([k, count]) => (
            <option key={k} value={k}>
              {kinds[k] ?? k}（{count}）
            </option>
          ))}
        </select>
      </div>
      <ul key={page + '-' + kind + '-' + query}>
        {rows.slice(page * pageSize, (page + 1) * pageSize).map((e) => {
          const href = detailLink(e, data.capabilities);
          return (
            <li key={JSON.stringify([e.kind, e.id, e.projectId, e.version])}>
              <span>{kinds[e.kind] ?? e.kind}</span>
              <div>
                {href ? (
                  <a
                    className="mod-link"
                    title={e.id}
                    href={'#' + href}
                    target="_blank"
                    rel="noopener noreferrer"
                  >
                    {e.name} <ArrowUpRight size={14} />
                  </a>
                ) : (
                  <strong title={e.id}>{e.name}</strong>
                )}
                {e.version ? ' · v' + e.version : null}
                {e.projectId && <small>{projects.get(e.projectId) ?? e.projectId}</small>}
              </div>
              {e.waiting ? (
                <b>待回执 {e.waiting}</b>
              ) : (
                <span>{e.status && (names[e.status] ?? e.status)}</span>
              )}
            </li>
          );
        })}
        {!rows.length && <li>没有匹配的对象</li>}
      </ul>
      {rows.length > pageSize && (
        <div className="mod-row">
          <small>
            第 {page + 1} / {Math.ceil(rows.length / pageSize)} 页 · 共 {rows.length} 项
          </small>
          <button
            type="button"
            className="text-button"
            disabled={!page}
            onClick={() => move(page - 1)}
          >
            上一页
          </button>
          <button
            type="button"
            className="text-button"
            disabled={(page + 1) * pageSize >= rows.length}
            onClick={() => move(page + 1)}
          >
            下一页
          </button>
        </div>
      )}
    </section>
  );
}

export type Selection = { impact: Impact; history?: number };
export function ModuleImpact({
  selection,
  data,
  close,
  again,
}: {
  selection: Selection;
  data: Management;
  close: () => void;
  again: () => Promise<void>;
}) {
  const { impact, history } = selection;
  const { module, action, revision, affected, token } = impact;
  const disable = action === 'DISABLE';
  const verb = disable ? '停用' : '启用';
  const [reason, setReason] = useState('');
  const [confirmed, setConfirmed] = useState(false);
  const [timeout, setTimeoutValue] = useState('30');
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  const [rejected, reject] = useState(false);
  const stale = rejected || revision !== data.current.revision || changing(data.current.phase);
  const allowed = !history && !stale && confirmed && reason.trim() && !busy;
  async function submit(event: FormEvent) {
    event.preventDefault();
    if (!allowed) return;
    setBusy(true);
    try {
      await post('/modules/apply', {
        module,
        action,
        expectedRevision: revision,
        token,
        affected,
        reason: reason.trim(),
        ...(disable ? { timeoutSeconds: Number(timeout) } : {}),
      });
      refreshModules();
      close();
    } catch (err) {
      setError(message(err));
      if (!(err instanceof ApiError) || err.status !== 400) {
        reject(true);
        setConfirmed(false);
        refreshModules();
      }
    } finally {
      setBusy(false);
    }
  }
  async function retry() {
    setBusy(true);
    try {
      await again();
      setConfirmed(false);
      reject(false);
      setError('');
    } catch (err) {
      setError(message(err));
    } finally {
      setBusy(false);
    }
  }
  return (
    <Modal
      wide
      busy={busy}
      title={
        (history ? '变更 #' + history + ' · ' : '预检') +
        verb +
        '「' +
        label(data.definitions, module) +
        '」'
      }
      description={
        '基于修订 ' +
        revision +
        ' · ' +
        affected.length +
        ' 个模块 · ' +
        impact.items.length +
        ' 个对象 · 待回执 ' +
        impact.waiting
      }
      onClose={close}
    >
      <form onSubmit={submit}>
        <div className="form-body mod-body">
          <div className="mod-summary">
            <strong>{history ? '当时确认的模块' : '将' + verb + '的全部模块'}</strong>
            <p>{affected.map((id) => label(data.definitions, id)).join('、')}</p>
            <small>
              {history
                ? '清单保留预检时的状态。详情链接打开当前可用的对象。'
                : disable
                  ? '立即拒绝新操作，等待已发送操作的回执。超时未明的结果需人工核实。'
                  : '启用后保留原配置。请逐项复核暂停的触发器和计划，不会自动补跑。'}
            </small>
          </div>
          <Objects impact={impact} data={data} />
          {!history && (
            <>
              <label className="mod-field">
                变更原因
                <input
                  type="text"
                  required
                  placeholder="说明操作目的，请勿填写密钥"
                  maxLength={240}
                  value={reason}
                  onChange={(e) => setReason(e.target.value)}
                  disabled={busy}
                />
              </label>
              {disable && (
                <label className="mod-timeout">
                  排空时限{' '}
                  <input
                    type="number"
                    required
                    min="1"
                    max="600"
                    value={timeout}
                    onChange={(e) => setTimeoutValue(e.target.value)}
                    disabled={busy}
                  />{' '}
                  秒（1 至 600）
                </label>
              )}
              <label className="mod-consent">
                <input
                  type="checkbox"
                  disabled={busy || stale}
                  checked={confirmed && !stale}
                  onChange={(e) => setConfirmed(e.target.checked)}
                />
                我已核对影响清单，同意{verb}以上 {affected.length} 个模块
              </label>
              <ErrorBanner error={error || (stale ? '当前状态已变化，请重新预检。' : '')} />
            </>
          )}
        </div>
        <div className="modal-footer">
          <button type="button" className="button secondary" disabled={busy} onClick={close}>
            {history ? '关闭清单' : '取消'}
          </button>
          {!history &&
            (stale ? (
              <button
                type="button"
                className="button primary"
                disabled={busy || changing(data.current.phase)}
                onClick={() => void retry()}
              >
                重新预检
              </button>
            ) : (
              <button
                type="submit"
                className={disable ? 'button danger' : 'button primary'}
                disabled={!allowed}
              >
                {busy ? '正在提交…' : '确认' + verb}
              </button>
            ))}
        </div>
      </form>
    </Modal>
  );
}
