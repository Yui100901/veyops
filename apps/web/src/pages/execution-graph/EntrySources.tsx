import './entry-sources.css';
import { useState } from 'react';
import { post, message } from '../../api';
import { ErrorBanner } from '../../components';
import {
  entrySources,
  entrySourceLabels,
  sourceOptions,
  sourceSummary,
  type EntrySource,
} from './entry-sources';
import type { GraphFlow } from './execution-graph-definition';
import type { SimplifiedStart } from './simplified-flow';

export function EntrySourceSettings({
  start,
  canEdit,
  change,
}: {
  start: SimplifiedStart;
  canEdit: boolean;
  change: (sources: EntrySource[]) => void;
}) {
  const sources = entrySources(start);
  return (
    <details className="graph-field-card" data-graph-node-field="start.allowedSources">
      <summary>
        启动来源 ·{' '}
        {sources.includes('MANUAL') ? '允许手动' : sources.length ? '已禁手动' : '已暂停'}
      </summary>
      <p className="field-note">
        仅影响当前开始节点。取消手动后，项目快捷运行、历史重跑、人工重试与 AI
        代执行都会关闭。已启动任务可继续处理。
      </p>
      {canEdit && (
        <div className="row-actions">
          <button
            type="button"
            className="button secondary small"
            onClick={() => change(['RESOURCE_EVENT'])}
          >
            仅资源事件
          </button>
          <button
            type="button"
            className="button secondary small"
            onClick={() => change(['UPSTREAM'])}
          >
            仅上游关联
          </button>
          <button
            type="button"
            className="button secondary small"
            onClick={() => change(['FLOW_CALL'])}
          >
            仅被调用
          </button>
        </div>
      )}
      <div className="entry-source-options">
        {sourceOptions.map((k) => (
          <label key={k} className="check">
            <input
              type="checkbox"
              disabled={!canEdit}
              checked={sources.includes(k)}
              onChange={(e) =>
                change(
                  sourceOptions.filter((v) => (v === k ? e.target.checked : sources.includes(v))),
                )
              }
            />
            {entrySourceLabels[k]}
          </label>
        ))}
      </div>
      <p className="field-note">
        发布后 · {sourceSummary(start)}
        。自动来源还需启用对应规则并获得授权。流程调用只保留已有调用的兼容支持。
      </p>
    </details>
  );
}

type Simulation = {
  nodes: {
    id: string;
    name: string;
    status: 'SIMULATED' | 'SKIPPED' | 'UNSUPPORTED' | 'BLOCKED';
    match?: string;
    sample?: boolean;
    reason?: string;
  }[];
};
const outcomes = {
  SIMULATED: '模拟通过',
  SKIPPED: '未选分支',
  UNSUPPORTED: '无法模拟',
  BLOCKED: '等待上游结果',
};

type Example = {
  value: number | string | boolean;
  label: string;
  options?: string[];
  path: string[];
};
function sampleFields(flow: GraphFlow) {
  const start = flow.nodes.find((n) => n.type === 'START')?.start;
  const fields: Example[] = (start?.parameters ?? []).map((p) => ({
    path: ['inputs', 'parameters', 'input:' + p.key],
    label: p.label ?? p.key,
    options: p.options,
    value:
      p.defaultValue ??
      (p.kind === 'NUMBER' ? 0 : p.kind === 'BOOLEAN' ? false : (p.options?.[0] ?? '')),
  }));
  const reads = flow.nodes.flatMap((n) => n.reads ?? []);
  for (const r of reads) {
    if (r.from !== 'EVENT' || fields.some((f) => f.path[0] === 'event' && f.path[1] === r.key))
      continue;
    fields.push({
      path: ['event', r.key],
      label: '事件 · ' + r.key,
      value: r.type === 'NUMBER' ? 32 : r.type === 'BOOLEAN' ? true : 'test',
    });
  }
  for (const n of flow.nodes) {
    if (!['READ_PROPERTY', 'QUERY_METRIC', 'QUERY_LOGS'].includes(n.type)) continue;
    const key =
      reads.find(
        (r) =>
          r.from === 'STEP' &&
          r.nodeId === n.id &&
          ['boolean', 'text', 'number', 'count'].includes(r.key),
      )?.key ?? 'number';
    fields.push(
      {
        path: ['samples', n.id, key],
        label: n.name + ' · ' + key,
        value: key === 'boolean' ? true : key === 'text' ? 'test' : 32,
      },
      {
        path: ['samples', n.id, 'quality'],
        label: n.name + ' · 数据质量',
        value: 'GOOD',
        options: ['GOOD', 'MISSING', 'STALE', 'FAILED'],
      },
    );
  }
  if (
    flow.nodes.some(
      (n) =>
        ['SWITCH', 'CONDITION'].includes(n.type) &&
        !n.reads?.length &&
        !n.condition?.parameterKey &&
        !n.branch?.parameterKey &&
        !n.switch?.parameterKey,
    )
  )
    fields.push({ path: ['inputs', 'value'], label: '条件测试值', value: '' });
  return fields;
}

function sampleData(fields: Example[], values: Record<string, string>) {
  const body: Record<string, unknown> = Object.create(null);
  for (const f of fields) {
    let dest = body;
    for (const name of f.path.slice(0, -1)) {
      dest[name] ??= Object.create(null);
      dest = dest[name] as Record<string, unknown>;
    }
    const raw = values[f.path.join('/')] ?? String(f.value);
    if (typeof f.value === 'number' && raw === '') continue;
    dest[f.path.at(-1)!] =
      typeof f.value === 'number'
        ? Number(raw)
        : typeof f.value === 'boolean'
          ? raw === 'true'
          : raw;
  }
  return body;
}
export function EntrySimulation({
  flow,
  path,
  version,
  manual,
}: {
  flow: GraphFlow;
  path: string;
  version: number;
  manual: boolean;
}) {
  const fields = sampleFields(flow);
  const [values, setValues] = useState<Record<string, string>>({});
  const [input, setInput] = useState<string>();
  const draft = JSON.stringify(sampleData(fields, values), null, 2);
  const [error, setError] = useState('');
  const [result, setResult] = useState<Simulation>();
  const [busy, setBusy] = useState(false);
  async function simulate() {
    setResult(undefined);
    setError('');
    setBusy(true);
    try {
      const body: unknown = JSON.parse(input ?? draft);
      if (!body || Array.isArray(body) || typeof body !== 'object')
        throw new Error('请提供测试数据对象');
      setResult(
        await post<Simulation>(path + '/flows/' + encodeURIComponent(flow.id) + '/simulate', {
          ...body,
          version,
        }),
      );
    } catch (e) {
      setError(e instanceof SyntaxError ? '测试输入不是有效的 JSON 对象' : message(e));
    } finally {
      setBusy(false);
    }
  }
  return (
    <section className="graph-field-card" aria-label="模拟执行链">
      <p className="field-note">
        启动来源 · {sourceSummary(flow.nodes.find((n) => n.type === 'START')?.start)}
      </p>
      {!manual && <strong>已禁止手动启动</strong>}
      <details>
        <summary>无副作用模拟</summary>
        <p className="field-note">
          只用测试值判断分支，不访问服务器、设备、仓库或审批，不发通知，不生成运行记录。可按查询节点
          ID 在 samples 中填入模拟结果。请勿填写凭据。
        </p>

        {fields.length > 0 && (
          <fieldset disabled={busy || input !== undefined} className="entry-simulation-inputs">
            {fields.map((f) => {
              const k = f.path.join('/');
              const value = values[k] ?? String(f.value);
              const change = (v: string) => {
                setValues((prev) => ({ ...prev, [k]: v }));
                setResult(undefined);
              };
              const choices =
                f.options ?? (typeof f.value === 'boolean' ? ['true', 'false'] : undefined);
              return (
                <label key={k} className="field">
                  {f.label}
                  {choices ? (
                    <select value={value} onChange={(e) => change(e.target.value)}>
                      {choices.map((c) => (
                        <option key={c} value={c}>
                          {c}
                        </option>
                      ))}
                    </select>
                  ) : (
                    <input
                      type={typeof f.value === 'number' ? 'number' : 'text'}
                      step={typeof f.value === 'number' ? 'any' : undefined}
                      value={value}
                      onChange={(e) => change(e.target.value)}
                    />
                  )}
                </label>
              );
            })}
          </fieldset>
        )}
        <details>
          <summary>自定义测试数据</summary>
          <label className="field">
            测试输入 JSON
            <textarea
              value={input ?? draft}
              spellCheck={false}
              rows={9}
              disabled={busy}
              onChange={(e) => {
                setInput(e.target.value);
                setResult(undefined);
              }}
            />
          </label>

          {input !== undefined && (
            <button
              type="button"
              disabled={busy}
              className="button secondary small"
              onClick={() => {
                setInput(undefined);
                setResult(undefined);
              }}
            >
              恢复表单值
            </button>
          )}
        </details>
        <button
          type="button"
          disabled={busy}
          className="button secondary small"
          onClick={() => void simulate()}
        >
          {busy ? '正在模拟…' : '模拟分支'}
        </button>
        <ErrorBanner error={error} />
        {result && (
          <ol aria-label="模拟路径" className="entry-simulation-results">
            {result.nodes.map((n) => (
              <li key={n.id} data-state={n.status}>
                <strong>{n.name}</strong> · {outcomes[n.status]}
                {n.match && ' · ' + n.match}
                {n.sample && ' · 样例数据'}
                {n.reason && <div className="field-note">{n.reason}</div>}
              </li>
            ))}
          </ol>
        )}
      </details>
    </section>
  );
}
