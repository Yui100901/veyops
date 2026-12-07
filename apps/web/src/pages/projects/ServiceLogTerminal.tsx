import { useEffect, useLayoutEffect, useRef, useState } from 'react';
import { ArrowDownToLine, Pause, Terminal } from 'lucide-react';
import { api, message } from '../../api';
import { ErrorBanner } from '../../components';

interface LogEntry {
  id: string;
  at: number;
  serverName: string;
  instance: string;
  instanceName: string;
  stream: string;
  message: string;
}
interface LogPage {
  items: LogEntry[];
  nextCursor: string | null;
}
interface Reading {
  page: LogPage;
  latestIds: Set<string>;
}

const clock = new Intl.DateTimeFormat('zh-CN', {
  month: '2-digit',
  day: '2-digit',
  hour: '2-digit',
  minute: '2-digit',
  second: '2-digit',
  hour12: false,
});

export function ServiceLogTerminal({
  base,
  query,
  onInstance,
}: {
  base: string;
  query: string;
  onInstance: (instance: string) => void;
}) {
  const [latest, setLatest] = useState<LogPage>();
  const [reading, setReading] = useState<Reading>();
  const [connection, setConnection] = useState<'连接中' | '实时' | '重连中' | '连接已关闭'>(
    '连接中',
  );
  const [attempt, setAttempt] = useState(0);
  const [olderLoading, setOlderLoading] = useState(false);
  const [error, setError] = useState('');
  const [connectionError, setConnectionError] = useState('');
  const scroll = useRef<HTMLDivElement>(null);
  const showEndOfPage = useRef(false);
  const request = useRef<AbortController | null>(null);
  const visible = reading?.page ?? latest;
  const unread = reading && latest?.items.some(({ id }) => !reading.latestIds.has(id));

  useEffect(() => {
    const stream = new EventSource('/api/v1' + base + '/stream?' + query);
    const fallback = new AbortController();
    let received = false;
    let requestedFallback = false;
    stream.onmessage = (event) => {
      const page: LogPage = JSON.parse(event.data);
      received = true;
      setLatest(page);
      setConnection('实时');
      setConnectionError('');
    };
    stream.onerror = () => {
      setConnection(stream.readyState === EventSource.CLOSED ? '连接已关闭' : '重连中');
      if (!requestedFallback && !received) {
        requestedFallback = true;
        void api<LogPage>(base + '/entries?' + query, { signal: fallback.signal })
          .then((page) => {
            if (!received && !fallback.signal.aborted) setLatest(page);
          })
          .catch((e) => {
            if (!received && !fallback.signal.aborted) setConnectionError(message(e));
          });
      }
    };
    return () => {
      stream.onmessage = stream.onerror = null;
      stream.close();
      fallback.abort();
      request.current?.abort();
    };
  }, [base, query, attempt]);

  useLayoutEffect(() => {
    if ((!reading || showEndOfPage.current) && scroll.current) {
      scroll.current.scrollTop = scroll.current.scrollHeight;
      showEndOfPage.current = false;
    }
  }, [visible, reading]);

  function pause() {
    if (latest && !reading)
      setReading({ page: latest, latestIds: new Set(latest.items.map(({ id }) => id)) });
  }
  function follow() {
    request.current?.abort();
    request.current = null;
    setOlderLoading(false);
    setReading(undefined);
    setError('');
  }
  async function older() {
    if (!visible?.nextCursor || request.current || !latest) return;
    const previous = reading ?? {
      page: latest,
      latestIds: new Set(latest.items.map(({ id }) => id)),
    };
    const controller = new AbortController();
    request.current = controller;
    setReading(previous);
    setOlderLoading(true);
    setError('');
    try {
      const params = new URLSearchParams(query);
      params.set('before', visible.nextCursor);
      const page = await api<LogPage>(base + '/entries?' + params, { signal: controller.signal });
      if (!controller.signal.aborted) {
        showEndOfPage.current = true;
        setReading({ ...previous, page });
      }
    } catch (e) {
      if (!controller.signal.aborted) setError(message(e));
    } finally {
      if (request.current === controller) {
        request.current = null;
        setOlderLoading(false);
      }
    }
  }
  return (
    <>
      <ErrorBanner error={error || connectionError} />
      <section className="service-log-terminal" aria-label="服务日志终端">
        <header className="service-log-terminal-toolbar">
          <Terminal size={15} aria-hidden="true" />
          <span role="status">
            {connection}
            {reading && ' · 已暂停'}
            {unread && ' · 有新日志'}
          </span>
          <div className="service-log-terminal-actions">
            {connection === '连接已关闭' && (
              <button
                type="button"
                onClick={() => {
                  setError('');
                  setConnection('连接中');
                  setAttempt((n) => n + 1);
                }}
              >
                重新连接
              </button>
            )}
            {visible?.nextCursor && (
              <button type="button" onClick={() => void older()} disabled={olderLoading}>
                {olderLoading ? '读取中…' : '查看更早日志'}
              </button>
            )}
            {reading ? (
              <button type="button" onClick={follow}>
                <ArrowDownToLine size={14} />
                回到底部
              </button>
            ) : (
              <button type="button" disabled={!latest} onClick={pause}>
                <Pause size={14} />
                暂停跟随
              </button>
            )}
          </div>
        </header>
        <div
          className="service-log-viewport"
          ref={scroll}
          tabIndex={0}
          aria-label="日志输出"
          role="region"
          onScroll={(e) => {
            const el = e.currentTarget;
            if (el.scrollHeight - el.clientHeight - el.scrollTop > 4) pause();
          }}
        >
          {visible?.items.length ? (
            <ol className="service-log-entries" aria-label="日志记录">
              {visible.items
                .slice()
                .reverse()
                .map((row) => (
                  <li key={row.id}>
                    <span className="service-log-entry-meta">
                      <time dateTime={new Date(row.at).toISOString()}>{clock.format(row.at)}</time>{' '}
                      <span>{row.serverName}</span>{' '}
                      <button
                        type="button"
                        title={'按实例筛选 ' + row.instance}
                        onClick={() => onInstance(row.instance)}
                      >
                        {row.instanceName || row.instance}
                      </button>{' '}
                      <span>{row.stream}</span>{' '}
                    </span>
                    <pre>{row.message}</pre>
                  </li>
                ))}
            </ol>
          ) : (
            <p className="service-log-empty">
              {visible ? '当前条件下暂无日志。' : '正在读取日志…'}
            </p>
          )}
        </div>
      </section>
    </>
  );
}
