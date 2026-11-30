import { useState } from 'react';
import type { ProjectDetail } from '../../../models';
import {
  effectiveNodeType,
  isReleaseNode,
  type GraphCanvas,
  type GraphNode,
} from '../execution-graph-definition';
import {
  producesWorkspace,
  simplifiedEnvironmentEntries,
  simplifiedEnvironmentPatch,
  simplifiedSourceDirectory,
  simplifiedTarget,
  type SimplifiedEnvironmentEntry,
  type SimplifiedRelease,
  type SimplifiedStart,
} from '../simplified-flow';
import { pathHighlight } from './execution-graph-draft-impact';

type Change = {
  id: string;
  title: string;
  overwrite: boolean;
  apply: (node: GraphNode) => GraphNode;
};

export function SimplifiedEntryCopy({
  canvas,
  source,
  project,
  onChange,
}: {
  canvas: GraphCanvas;
  source: GraphNode;
  project: ProjectDetail;
  onChange: (next: GraphCanvas) => void;
}) {
  const [selected, setSelected] = useState<Record<string, boolean>>({});
  const [notice, setNotice] = useState('');
  const start = source.start ?? {};
  const sourcePath = pathHighlight(canvas, source.id);
  const mainNodes = canvas.nodes.filter(({ id }) => sourcePath?.nodes.has(id));
  const releaseAction = mainNodes.find(isReleaseNode);
  const sharedBuild = mainNodes.find((node) => effectiveNodeType(node) === 'BUILD');
  if (!releaseAction || !sharedBuild) return null;

  const included = (item: Change) => selected[item.id] ?? !item.overwrite;
  const release = start.release ?? {};
  const compose = release.compose;
  function sourceDirectory(repositoryId?: string) {
    const repo = project.repositories.find(({ id }) => id === repositoryId);
    return repo && simplifiedSourceDirectory(repo.cloneUrl);
  }
  const destinations = canvas.endpoints.flatMap(({ startId, endId }) => {
    if (startId === source.id) return [];
    const entry = canvas.nodes.find(({ id }) => id === startId);
    const end = canvas.nodes.find(({ id }) => id === endId);
    const path = pathHighlight(canvas, startId)?.nodes;
    if (!entry || !path) return [];
    const nodes = canvas.nodes.filter(({ id }) => path.has(id));
    const builds = path.has(sharedBuild.id) && !nodes.some(isReleaseNode);
    const deploys = path.has(releaseAction.id) && !nodes.some(producesWorkspace);
    if (!builds && !deploys) return [];

    const draft = entry.start ?? {};
    const changes: Change[] = [];
    const add = (key: string, title: string, overwrite: boolean, patch: Partial<SimplifiedStart>) =>
      changes.push({
        id: entry.id + ':' + key,
        title,
        overwrite,
        apply: (node) => ({ ...node, start: { ...node.start, ...structuredClone(patch) } }),
      });
    const addRelease = (
      key: string,
      title: string,
      overwrite: boolean,
      patch: Partial<SimplifiedRelease>,
    ) =>
      changes.push({
        id: entry.id + ':' + key,
        title,
        overwrite,
        apply: (node) => ({
          ...node,
          start: { ...node.start, release: { ...node.start?.release, ...structuredClone(patch) } },
        }),
      });
    if (builds && start.sources?.some(({ repositoryId }) => repositoryId))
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
    if (release.serviceId && release.serviceId !== draft.release?.serviceId)
      addRelease(
        'service',
        draft.release?.artifactId ? '项目服务（清除旧服务的固定产物）' : '项目服务',
        Boolean(draft.release?.serviceId),
        {
          serviceId: release.serviceId,
          artifactId: undefined,
        },
      );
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
    const workspaceComposePath = compose?.path.replace(/^\.\//, '');
    const composeSource = compose?.sourceId
      ? start.sources?.find(({ id }) => id === compose.sourceId)
      : start.sources?.find(({ repositoryId }) => {
          const directory = sourceDirectory(repositoryId);
          return directory && workspaceComposePath?.startsWith(directory + '/');
        });
    const receivingSource = receivingSources?.find(
      ({ repositoryId }) => repositoryId && repositoryId === composeSource?.repositoryId,
    );
    const receivingDirectory = sourceDirectory(receivingSource?.repositoryId);
    const composePath =
      !workspaceComposePath || (compose?.sourceId && !receivingDirectory)
        ? undefined
        : compose?.sourceId
          ? `${receivingDirectory}/${workspaceComposePath}`
          : !composeSource || receivingDirectory
            ? workspaceComposePath
            : undefined;
    const images = end?.finish?.images ?? [];
    const composeArtifactDefinitionId = release.composeArtifactDefinitionId;
    if (builds && end && (composePath || composeArtifactDefinitionId)) {
      const selectedImages = release.imageIds ?? (release.imageId ? [release.imageId] : []);
      for (const image of images) {
        if (
          (images.length !== 1 && !selectedImages.includes(image.id)) ||
          (composeArtifactDefinitionId
            ? image.composeArtifactDefinitionId === composeArtifactDefinitionId
            : image.composePath === composePath)
        )
          continue;
        changes.push({
          id: end.id + ':compose:' + image.id,
          title: '构建结束归档 Compose · ' + (image.name || image.id),
          overwrite: Boolean(image.composePath || image.composeArtifactDefinitionId),
          apply: (node) => ({
            ...node,
            finish: {
              ...node.finish,
              images: node.finish?.images?.map((item) =>
                item.id === image.id ? { ...item, composePath, composeArtifactDefinitionId } : item,
              ),
            },
          }),
        });
      }
    }
    return changes.length ? [{ entry, end, changes }] : [];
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
              destinations.reduce((value, { entry, end, changes }) => {
                if (node.id !== entry.id && node.id !== end?.id) return value;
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
