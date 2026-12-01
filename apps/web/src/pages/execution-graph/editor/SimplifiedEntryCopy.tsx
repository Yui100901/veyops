import { useState } from 'react';
import type { GraphCanvas, GraphNode } from '../execution-graph-definition';
import {
  simplifiedEnvironmentEntries,
  simplifiedEnvironmentPatch,
  simplifiedTarget,
  type SimplifiedEnvironmentEntry,
  type SimplifiedStart,
} from '../simplified-flow';

type Change = {
  id: string;
  title: string;
  overwrite: boolean;
  apply: (node: GraphNode) => GraphNode;
};

export function SimplifiedEntryCopy({
  canvas,
  source,
  onChange,
}: {
  canvas: GraphCanvas;
  source: GraphNode;
  onChange: (next: GraphCanvas) => void;
}) {
  const [selected, setSelected] = useState<Record<string, boolean>>({});
  const [notice, setNotice] = useState('');
  const start = source.start ?? {};
  const included = (item: Change) => selected[item.id] ?? !item.overwrite;
  const serviceId = start.release?.serviceId;
  const destinations = canvas.nodes.flatMap((entry) => {
    if (entry.type !== 'START' || entry.id === source.id) return [];
    const draft = entry.start ?? {};
    const changes: Change[] = [];
    const add = (key: string, title: string, overwrite: boolean, patch: Partial<SimplifiedStart>) =>
      changes.push({
        id: entry.id + ':' + key,
        title,
        overwrite,
        apply: (node) => ({ ...node, start: { ...node.start, ...structuredClone(patch) } }),
      });
    if (start.sources?.some(({ repositoryId }) => repositoryId))
      add(
        'sources',
        '仓库与版本',
        Boolean(draft.sources?.some(({ repositoryId }) => repositoryId)),
        { sources: start.sources },
      );
    const targets = simplifiedTarget(start);
    const draftTargets = simplifiedTarget(draft);
    if (targets)
      add(
        'execution',
        '执行服务器',
        Boolean(
          draftTargets &&
          (draftTargets.serverIds.length !== targets.serverIds.length ||
            draftTargets.serverIds.some((id) => !targets.serverIds.includes(id))),
        ),
        { execution: targets },
      );
    if (serviceId && serviceId !== draft.release?.serviceId)
      add('service', '项目服务', Boolean(draft.release?.serviceId), {
        release: { serviceId },
      });
    if (start.artifacts?.length)
      add('artifacts', '引用产物与来源', Boolean(draft.artifacts?.length), {
        artifacts: start.artifacts,
      });
    const sourceChange = changes.find(({ id }) => id === entry.id + ':sources');
    const receivingSources = sourceChange && included(sourceChange) ? start.sources : draft.sources;
    const destinationEnvironment = simplifiedEnvironmentEntries(draft);
    const mapFileSource = (id: string, from: SimplifiedStart['sources']) => {
      const repositoryId = from?.find((item) => item.id === id)?.repositoryId;
      return (
        receivingSources?.find((item) => item.id === id && item.repositoryId === repositoryId) ??
        receivingSources?.find((item) => repositoryId && item.repositoryId === repositoryId)
      )?.id;
    };
    if (
      sourceChange &&
      included(sourceChange) &&
      destinationEnvironment.some((item) => item.kind === 'FILE')
    ) {
      const apply = sourceChange.apply;
      sourceChange.apply = (node) => {
        const patched = apply(node);
        return {
          ...patched,
          start: {
            ...patched.start,
            ...simplifiedEnvironmentPatch(
              destinationEnvironment.map((item) =>
                item.kind === 'FILE'
                  ? { ...item, sourceId: mapFileSource(item.sourceId, draft.sources) ?? '' }
                  : item,
              ),
            ),
          },
        };
      };
    }
    const availableEnvironment = simplifiedEnvironmentEntries(
      start,
    ).flatMap<SimplifiedEnvironmentEntry>((item) => {
      if (item.kind !== 'FILE') return [item];
      const sourceId = mapFileSource(item.sourceId, start.sources);
      return sourceId ? [{ ...item, sourceId }] : [];
    });
    if (availableEnvironment.length)
      add(
        'environment',
        '环境变量及加载顺序',
        Boolean(destinationEnvironment.length),
        simplifiedEnvironmentPatch(availableEnvironment),
      );
    return changes.length ? [{ entry, changes }] : [];
  });
  if (!destinations.length) return null;
  return (
    <details className="graph-field-card">
      <summary>复制配置到其他入口</summary>
      <p className="field-note">来源 · {source.name}。选择要写入的字段，已有配置默认保留。</p>
      {destinations.map(({ entry, changes }) => (
        <fieldset key={entry.id} className="graph-fields">
          <legend>目标 · {entry.name}</legend>
          {changes.map((item) => (
            <label key={item.id} className="checkbox-row">
              <input
                type="checkbox"
                checked={included(item)}
                onChange={(event) => {
                  setNotice('');
                  setSelected({ ...selected, [item.id]: event.target.checked });
                }}
              />
              {item.title}
              {item.overwrite ? '（覆盖已有配置）' : ''}
            </label>
          ))}
        </fieldset>
      ))}
      <div className="heading-actions">
        <button
          type="button"
          className="button secondary small"
          disabled={!destinations.some(({ changes }) => changes.some(included))}
          onClick={() => {
            const nodes = canvas.nodes.map((node) =>
              destinations.reduce((value, { entry, changes }) => {
                if (node.id !== entry.id) return value;
                return changes.reduce(
                  (next, item) =>
                    included(item) && item.id.startsWith(node.id + ':') ? item.apply(next) : next,
                  value,
                );
              }, node),
            );
            onChange({ ...canvas, nodes });
            setSelected({});
            setNotice('已复制到草稿，保存前可撤销。');
          }}
        >
          复制选中的配置
        </button>
        {notice && <span role="status">{notice}</span>}
      </div>
    </details>
  );
}
