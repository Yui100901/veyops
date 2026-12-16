import { AgentGraphPreview, type AgentGraphDefinition } from './AgentGraphPreview';
import { useState } from 'react';
import { api, message, navigate, post } from '../../api';
import { ErrorBanner } from '../../components';
import type { GraphDocument } from '../execution-graph/execution-graph-definition';
import { graphWorkbenchPath } from '../execution-graph/graph-workbench-context';
import { generateServiceAddresses } from '../projects/service-address-generation';

type GraphSuggestion = {
  projectId: string;
  serverIds?: string[];
  definition: AgentGraphDefinition & {
    proposedService?: {
      id: string;
      name: string;
      slug: string;
      serviceType: string;
      ports?: { port: number; protocol: 'http' | 'https' }[];
    };
    proposedArtifacts?: {
      id: string;
      name: string;
      slug: string;
      kind: string;
      relativePath?: string;
      source?: 'RUN_PARAMETER';
    }[];
  };
};

function ProjectDraft({
  result,
  conversationId,
  messageId,
  canEdit,
  openPage,
  followUp,
}: {
  result: GraphSuggestion;
  conversationId: string;
  messageId: string;
  canEdit: boolean;
  openPage: () => void;
  followUp?: (prompt: string) => void;
}) {
  const { projectId, serverIds = [], definition } = result;
  const { canvas, proposedService, proposedArtifacts = [] } = definition;
  const params = definition.templateAdvice?.parameters;
  const [change, setChange] = useState('serverIds');
  const gaps = definition.requirements?.filter((r) => r.status === 'MISSING') ?? [];
  const [addAddresses, setAddAddresses] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  async function apply() {
    if (!canEdit || busy) return;
    setBusy(true);
    setError('');
    try {
      const path = '/projects/' + encodeURIComponent(projectId) + '/execution-graph';
      const current = await api<GraphDocument>(path);
      const draft = current.draft.canvas;
      if (draft?.model !== 'FLOW_V2') throw new Error('请先在项目中创建可编辑的执行图草稿。');
      const selected = definition.startId;
      let startId = selected;
      if (!draft.endpoints.some(({ startId: id }) => id === selected)) {
        const { placeFlowTemplate } =
          await import('../execution-graph/editor/ExecutionGraphCanvas');
        let addresses;
        if (proposedService) {
          const { ports } = proposedService;
          const generated =
            addAddresses && serverIds.length && ports?.length
              ? (
                  await Promise.all(
                    ports.map(({ port, protocol }) =>
                      generateServiceAddresses(projectId, serverIds, protocol, port),
                    ),
                  )
                ).flat()
              : [];
          addresses = [...new Map(generated.map(({ name, url }) => [url, { name, url }])).values()];
        }
        const saved = await post<{ startId: string }>(path + '/ai-draft/apply', {
          expectedRevision: current.revision,
          conversationId,
          messageId,
          positions: Object.fromEntries(
            placeFlowTemplate(draft, canvas).map(({ id, position }) => [id, position]),
          ),
          addresses,
        });
        startId = saved.startId;
      }
      navigate(graphWorkbenchPath(projectId, { pane: 'draft', node: startId, flow: startId }));
      openPage();
    } catch (cause) {
      setError(message(cause));
    } finally {
      setBusy(false);
    }
  }
  return (
    <details className="agent-tool" open>
      <summary>
        项目执行链草案 · {canvas.nodes.find((n) => n.id === definition.startId)?.name}
      </summary>
      <AgentGraphPreview definition={definition} />
      {followUp && definition.templateAdvice?.canRepair && gaps.length > 0 && (
        <button
          type="button"
          className="button small secondary"
          onClick={() =>
            followUp(
              '基于草稿 ' +
                messageId +
                ' 修复缺项，保留已核实的绑定和命令。项目 ' +
                projectId +
                '。请优先核对' +
                gaps.map((r) => r.scope + '的' + r.label).join('、') +
                '。只生成草稿。',
            )
          }
        >
          追问并修复缺项
        </button>
      )}
      {params && followUp && (
        <details>
          <summary>局部修改</summary>
          <div className="agent-actions">
            <select
              value={change}
              aria-label="修改草稿中的一项"
              onChange={(event) => setChange(event.target.value)}
            >
              <option value="serverIds">主入口服务器</option>
              <option value="serviceId">关联服务</option>
              {params.repositoryId && <option value="ref">主仓库版本</option>}
              {params.buildCommand && <option value="buildCommand">构建命令</option>}
              {params.deployCommand && <option value="deployCommand">部署命令</option>}
              {params.triggers?.length ? <option value="triggers">触发规则</option> : null}
              {params.artifactInputs
                ?.filter((a) => ['FIXED', 'RUN_PARAMETER'].includes(a.source))
                .map((a) => (
                  <option
                    key={a.artifactDefinitionId}
                    value={'artifactInputs ' + a.artifactDefinitionId}
                  >
                    版本 ·{' '}
                    {definition.artifactSlugs?.[a.artifactDefinitionId] ?? a.artifactDefinitionId}
                  </option>
                ))}
            </select>
            <button
              type="button"
              className="button small secondary"
              onClick={() =>
                followUp(
                  '基于草稿 ' +
                    messageId +
                    ' 只改 ' +
                    change +
                    '，项目 ' +
                    projectId +
                    '，其余不变。请将该项改为',
                )
              }
            >
              填写修改要求
            </button>
          </div>
        </details>
      )}
      {proposedService && <p>拟创建服务 · {proposedService.name}</p>}
      {proposedArtifacts.length > 0 && (
        <p>
          拟创建产物定义 ·{' '}
          {proposedArtifacts
            .map(({ name, relativePath, source }) =>
              [name, relativePath, source === 'RUN_PARAMETER' && '待登记版本']
                .filter(Boolean)
                .join(' · '),
            )
            .join('、')}
        </p>
      )}
      {proposedService?.ports?.length && serverIds.length > 0 ? (
        <label className="checkbox-row">
          <input
            type="checkbox"
            checked={addAddresses}
            disabled={busy}
            onChange={(e) => setAddAddresses(e.target.checked)}
          />
          为关联服务器生成访问地址
        </label>
      ) : null}
      <details>
        <summary>完整配置</summary>
        <pre>{JSON.stringify(definition, null, 2)}</pre>
      </details>
      <ErrorBanner error={error} />
      {canEdit && (
        <button className="button secondary small" onClick={() => void apply()} disabled={busy}>
          {busy ? '正在保存…' : '采用并打开项目草稿'}
        </button>
      )}
    </details>
  );
}
function record(value: unknown): value is Record<string, unknown> {
  return value !== null && typeof value === 'object' && !Array.isArray(value);
}

export function AgentToolResult({
  content,
  id,
  conversationId,
  canEdit,
  openPage,
  followUp,
}: {
  content: string;
  id: string;
  conversationId: string;
  canEdit: boolean;
  openPage: () => void;
  followUp?: (prompt: string) => void;
}) {
  let parsed: unknown;
  try {
    parsed = JSON.parse(content);
  } catch {
    parsed = content;
  }
  if (record(parsed)) {
    const def = parsed.definition;
    if (
      parsed.type === 'PROJECT_GRAPH' &&
      typeof parsed.projectId === 'string' &&
      record(def) &&
      record(def.canvas) &&
      Array.isArray(def.canvas.nodes) &&
      Array.isArray(def.canvas.endpoints) &&
      typeof def.startId === 'string'
    ) {
      return (
        <ProjectDraft
          followUp={followUp}
          result={parsed as unknown as GraphSuggestion}
          conversationId={conversationId}
          messageId={id}
          canEdit={canEdit}
          openPage={openPage}
        />
      );
    }
    if (parsed.type === 'OPERATION_PLAN' && record(def) && record(def.canvas)) {
      const url =
        '#/operations/plans?' +
        new URLSearchParams({ draftConversation: conversationId, draftMessage: id });
      return (
        <details open className="agent-tool">
          <summary>运维方案草案 · {String(def.name ?? '')}</summary>
          <pre>{JSON.stringify(def, null, 2)}</pre>
          {canEdit && (
            <a className="button small secondary" href={url} onClick={openPage}>
              在画布中审阅
            </a>
          )}
        </details>
      );
    }
    if (
      parsed.kind === 'RECOMMENDATION' &&
      record(parsed.plan) &&
      typeof parsed.plan.id === 'string' &&
      typeof parsed.plan.version === 'number'
    ) {
      return (
        <a
          className="text-link"
          href={
            '#/operations/plans?' +
            new URLSearchParams({ planId: parsed.plan.id, version: String(parsed.plan.version) })
          }
          onClick={openPage}
        >
          查看推荐方案 · {String(parsed.plan.name)}
        </a>
      );
    }
    if (parsed.status === 'TASK_CREATED' && typeof parsed.taskId === 'string')
      return (
        <a
          className="text-link"
          href={'#/tasks/' + encodeURIComponent(parsed.taskId)}
          onClick={openPage}
        >
          查看执行任务
        </a>
      );
    if (parsed.kind === 'PULL_REQUEST' && typeof parsed.url === 'string') {
      try {
        const url = new URL(parsed.url);
        if (['https:', 'http:'].includes(url.protocol) && !url.username && !url.password)
          return (
            <a className="text-link" href={url.href} target="_blank" rel="noreferrer">
              查看 Pull Request #{String(parsed.number ?? '')}
            </a>
          );
      } catch {
        /* Render saved details below. */
      }
    }
  }
  return (
    <details className="agent-tool">
      <summary>工具结果</summary>
      <pre>{typeof parsed === 'string' ? parsed : JSON.stringify(parsed, null, 2)}</pre>
    </details>
  );
}
