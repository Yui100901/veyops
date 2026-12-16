import { useEffect, useState } from 'react';
import { RefreshCw } from 'lucide-react';
import { api, ApiError, message } from '../../api';
import { ErrorBanner, Field } from '../../components';
import { monitorStatusNames, monitorStatusTone } from './monitor-activity';
import { runtimeLabels } from './monitor-types';
import type { Inventory, RuntimeService } from './RuntimeServiceList';
import './runtime-picker.css';

const statuses = ['RUNNING', 'STOPPED', 'FAILED', 'RESTARTING', 'UNKNOWN'] as const;
const emptyFilter = { keyword: '', type: '', status: '' };
const pageSize = 20;

export function RuntimePicker({
  serverId,
  onSelect,
}: {
  serverId: string;
  onSelect: (item: RuntimeService) => void;
}) {
  const [inventory, setInventory] = useState<Inventory>();
  const [error, setError] = useState('');
  const [version, setVersion] = useState(0);
  const [filters, setFilters] = useState(emptyFilter);
  const [limit, setLimit] = useState(pageSize);
  const loading = !error && !inventory;
  useEffect(() => {
    const controller = new AbortController();
    const { signal } = controller;
    api<Inventory>('/servers/' + encodeURIComponent(serverId) + '/runtime-services', { signal })
      .then((data) => {
        if (!signal.aborted) setInventory(data);
      })
      .catch((cause) => {
        if (!signal.aborted)
          setError(
            cause instanceof ApiError && cause.status === 403
              ? '没有读取此服务器实例的权限。'
              : message(cause),
          );
      });
    return () => controller.abort();
  }, [serverId, version]);

  function filter(next: Partial<typeof emptyFilter>) {
    setLimit(pageSize);
    setFilters({ ...filters, ...next });
  }
  const needle = filters.keyword.trim().toLowerCase();
  const matches = inventory?.items.filter(
    (item) =>
      (!filters.type || filters.type === item.type) &&
      (!filters.status || filters.status === item.status) &&
      (!needle ||
        [item.name, item.image, item.id, item.composeProject, item.detail].some((field) =>
          field?.toLowerCase().includes(needle),
        )),
  );

  return (
    <section className="runtime-picker" aria-label="选择已有实例">
      <div className="runtime-picker-filters">
        <Field label="查找实例">
          <input
            type="search"
            value={filters.keyword}
            placeholder="名称、镜像、ID 或 Compose 项目"
            onChange={(e) => filter({ keyword: e.target.value })}
            onKeyDown={(e) => {
              if (e.key === 'Enter') e.preventDefault();
            }}
          />
        </Field>
        <Field label="实例类型">
          <select value={filters.type} onChange={(e) => filter({ type: e.target.value })}>
            <option value="">全部类型</option>
            {Object.entries(runtimeLabels).map(([key, label]) => (
              <option key={key} value={key}>
                {label}
              </option>
            ))}
          </select>
        </Field>
        <Field label="实例状态">
          <select value={filters.status} onChange={(e) => filter({ status: e.target.value })}>
            <option value="">全部状态</option>
            {statuses.map((status) => (
              <option key={status} value={status}>
                {monitorStatusNames[status]}
              </option>
            ))}
          </select>
        </Field>
        <button
          type="button"
          className="button secondary small"
          onClick={() => filter(emptyFilter)}
        >
          清空筛选
        </button>
        <button
          type="button"
          className="button secondary small"
          disabled={loading}
          onClick={() => {
            setInventory(undefined);
            setError('');
            setVersion((n) => n + 1);
          }}
        >
          <RefreshCw size={14} /> 刷新实例
        </button>
      </div>
      <ErrorBanner error={error} />
      {inventory?.errors.map((failure) => (
        <ErrorBanner
          key={failure.type}
          error={runtimeLabels[failure.type] + ' · ' + failure.message}
        />
      ))}
      <small role="status" className="field-note">
        {loading
          ? '正在读取 Docker 和 systemd 实例…'
          : error || inventory?.errors.length === 2
            ? '可手动填写匹配信息，或刷新重试。'
            : matches?.length
              ? '找到 ' + matches.length + ' 个实例，点选可填入匹配信息。'
              : inventory?.items.length
                ? '没有符合筛选条件的实例。'
                : '未发现可选实例，可手动填写匹配信息。'}
      </small>
      {!!matches?.length && (
        <div className="runtime-picker-results">
          {matches.slice(0, limit).map((item) => (
            <button type="button" key={item.type + ':' + item.id} onClick={() => onSelect(item)}>
              <span>
                <strong>{item.name}</strong>
                <small>
                  {[
                    runtimeLabels[item.type],
                    item.image,
                    item.composeProject && 'Compose · ' + item.composeProject,
                    item.type === 'DOCKER' && item.id.slice(0, 12),
                    item.detail,
                  ]
                    .filter(Boolean)
                    .join(' · ')}
                </small>
              </span>
              <span className={'status ' + monitorStatusTone(item.status)}>
                {monitorStatusNames[item.status]}
              </span>
            </button>
          ))}
          {limit < matches.length && (
            <button
              type="button"
              className="text-button"
              onClick={() => setLimit(limit + pageSize)}
            >
              显示更多实例
            </button>
          )}
        </div>
      )}
    </section>
  );
}
