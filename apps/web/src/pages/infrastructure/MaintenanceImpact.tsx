import { useState } from 'react';
import { formatTime, message, post } from '../../api';
import { ErrorBanner, Field, Modal } from '../../components';

type Host = { id: string; name: string };
export type Impact = {
  generatedAt: number;
  startsAt: number;
  endsAt: number;
  servers: Host[];
  services: {
    name: string;
    positions: {
      serverId: string;
      host: string;
      affected: boolean;
      health: string;
      unavailableReason?: string | null;
      checkedAt: number | null;
      href: string;
    }[];
  }[];
  evidence: {
    serverId: string;
    source: string;
    name: string;
    detail: string;
    href: string;
    at?: number;
  }[];
};
export function ImpactReport({ value }: { value: Impact }) {
  return (
    <section aria-label="维护影响">
      <h3>维护影响</h3>
      <p>
        生成于 {formatTime(value.generatedAt)} · {formatTime(value.startsAt)} 至{' '}
        {formatTime(value.endsAt)}
      </p>
      {value.services.map((s, i) => (
        <details key={i} open>
          <summary>
            {s.name} · 受影响 {s.positions.filter((l) => l.affected).length}/{s.positions.length}{' '}
            个登记位置
          </summary>
          {s.positions.map((p) => (
            <p key={p.href}>
              <a href={p.href}>{p.host}</a> · {p.affected ? '窗口内' : '其他位置'} · {p.health}
              {p.unavailableReason && `（${p.unavailableReason}）`} ·{' '}
              {p.checkedAt ? formatTime(p.checkedAt) : '未采样'}
            </p>
          ))}
        </details>
      ))}
      {value.servers.map((host) => (
        <details key={host.id} open>
          <summary>{host.name}</summary>
          {value.evidence
            .filter((e) => e.serverId === host.id)
            .map((e, i) => (
              <p key={i}>
                <a href={e.href}>{e.name}</a> · {e.source} · {e.detail}
                {e.at ? ' · ' + formatTime(e.at) : ''}
              </p>
            ))}
          {!value.evidence.some((e) => e.serverId === host.id) && <p>没有查到其他关联记录。</p>}
        </details>
      ))}
      <p className="field-note">
        仅覆盖平台登记与采样记录。超过 90
        秒的运行采样显示未知。其他位置的健康状态不能保证服务可用；运行时选机及未登记的进程、作业无法预判。
      </p>
    </section>
  );
}
const local = (n: number) =>
  new Date(n - new Date(n).getTimezoneOffset() * 60_000).toISOString().slice(0, 16);
export function ImpactButton({
  servers,
  groups = [],
  initial,
}: {
  servers: Host[];
  groups?: { id: string; name: string; serverIds?: string[] }[];
  initial?: string;
}) {
  const [open, setOpen] = useState(false);
  return (
    <>
      <button className="button secondary small" type="button" onClick={() => setOpen(true)}>
        维护前影响预览
      </button>
      {open && (
        <ImpactEditor
          servers={servers}
          groups={groups}
          initial={initial}
          close={() => setOpen(false)}
        />
      )}
    </>
  );
}
function ImpactEditor({
  servers,
  groups,
  initial,
  close,
}: {
  servers: Host[];
  groups: { id: string; name: string }[];
  initial?: string;
  close: () => void;
}) {
  const [ids, setIds] = useState<string[]>(initial ? [initial] : []),
    [group, setGroup] = useState('');
  const [start, setStart] = useState(() => local(Date.now())),
    [end, setEnd] = useState(() => local(Date.now() + 3600000));
  const [value, setValue] = useState<Impact>(),
    [busy, setBusy] = useState(false),
    [error, setError] = useState('');
  async function preview() {
    setValue(undefined);
    setError('');
    setBusy(true);
    try {
      const members = group
        ? (
            await post<{ servers: Host[] }>('/maintenance-windows/preview', {
              scopeType: 'GROUP',
              scopeId: group,
            })
          ).servers.map((s) => s.id)
        : ids;
      setValue(
        await post<Impact>('/maintenance-windows/impact', {
          serverIds: members,
          startsAt: new Date(start).getTime(),
          endsAt: new Date(end).getTime(),
        }),
      );
    } catch (e) {
      setError(message(e));
    } finally {
      setBusy(false);
    }
  }
  return (
    <Modal title="维护前影响预览" onClose={close} busy={busy} wide>
      <div className="form-body">
        <fieldset disabled={busy} onChange={() => setValue(undefined)}>
          {!!groups.length && (
            <Field label="分组">
              <select value={group} onChange={(e) => setGroup(e.target.value)}>
                <option value="">自行选择服务器</option>
                {groups.map((g) => (
                  <option key={g.id} value={g.id}>
                    {g.name}
                  </option>
                ))}
              </select>
            </Field>
          )}
          {!group && (
            <fieldset>
              <legend>服务器</legend>
              <div>
                {servers.map((s) => (
                  <label key={s.id} className="checkbox-row">
                    <input
                      type="checkbox"
                      checked={ids.includes(s.id)}
                      onChange={(e) =>
                        setIds(e.target.checked ? [...ids, s.id] : ids.filter((id) => id !== s.id))
                      }
                    />
                    {s.name}
                  </label>
                ))}
              </div>
            </fieldset>
          )}
          <div className="form-grid">
            <Field label="预计开始">
              <input
                type="datetime-local"
                value={start}
                onChange={(e) => setStart(e.target.value)}
              />
            </Field>
            <Field label="预计结束">
              <input type="datetime-local" value={end} onChange={(e) => setEnd(e.target.value)} />
            </Field>
          </div>
          <button
            type="button"
            className="button primary"
            disabled={(!ids.length && !group) || !start || !end}
            onClick={() => void preview()}
          >
            计算影响
          </button>
        </fieldset>
        <ErrorBanner error={error} />
        {value && <ImpactReport value={value} />}
      </div>
    </Modal>
  );
}
