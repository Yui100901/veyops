import { useCallback, useEffect, useRef, useState } from 'react';
import { api, ApiError, message } from '../../api';

interface LogSample {
  lines: string[];
  observedAt: number;
  cursor: string;
  unchanged: boolean;
}

export function useRuntimeLogTail(path: string, follow: boolean) {
  const [data, setData] = useState<Pick<LogSample, 'lines' | 'observedAt'>>();
  const [error, setError] = useState('');
  const cursor = useRef('');
  const pending = useRef<AbortController | null>(null);
  const reload = useCallback(async () => {
    if (pending.current) return;
    const request = new AbortController();
    pending.current = request;
    try {
      const url = cursor.current ? path + '&cursor=' + encodeURIComponent(cursor.current) : path;
      const sample = await api<LogSample>(url, { signal: request.signal });
      if (request.signal.aborted) return;
      cursor.current = sample.cursor;
      setData((previous) => ({
        lines: sample.unchanged && previous ? previous.lines : sample.lines,
        observedAt: sample.observedAt,
      }));
      setError('');
    } catch (cause) {
      if (request.signal.aborted) return;
      if (cause instanceof ApiError && [401, 403, 404, 409].includes(cause.status)) {
        cursor.current = '';
        setData(undefined);
      }
      setError(message(cause));
    } finally {
      if (pending.current === request) pending.current = null;
    }
  }, [path]);

  useEffect(() => {
    cursor.current = '';
    setData(undefined);
    setError('');
    void reload();
    return () => {
      pending.current?.abort();
      pending.current = null;
    };
  }, [reload]);

  useEffect(() => {
    if (!follow) return;
    const refreshVisible = () => {
      if (!document.hidden) void reload();
    };
    const timer = window.setInterval(refreshVisible, 5000);
    document.addEventListener('visibilitychange', refreshVisible);
    return () => {
      window.clearInterval(timer);
      document.removeEventListener('visibilitychange', refreshVisible);
    };
  }, [follow, reload]);

  return { data, error, loading: !data && !error, reload };
}
