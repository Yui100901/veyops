import { useState, type FormEvent } from 'react';
import { Check, Sparkles } from 'lucide-react';
import { api, message, navigate, post } from '../../api';
import { ErrorBanner, Field, Section } from '../../components';
import type { ProjectDetail, Service, User } from '../../models';
import { placeFlowTemplate } from '../execution-graph/editor/ExecutionGraphCanvas';
import {
  GraphFieldValue,
  useProjectEnvironmentSets,
} from '../execution-graph/editor/ExecutionGraphFields';
import {
  graphNodeTypeLabel,
  type GraphDocument,
  type GraphFlowExpansion,
} from '../execution-graph/execution-graph-definition';
import { graphWorkbenchPath } from '../execution-graph/graph-workbench-context';
import type { SimplifiedGitRef } from '../execution-graph/simplified-flow';
import { BatchTargetPicker, useBatchTargetResources } from '../operations/CompactTargetPicker';
import { artifactKindLabel, type ArtifactKind } from '../delivery/Delivery';
import type { ProjectScope } from './project-workspace-route';
import { generateServiceAddresses } from './service-address-generation';
import './project-ai-assistant.css';

type ProposedService = Pick<Service, 'id' | 'name' | 'slug' | 'serviceType'> & {
  ports: { port: number; protocol: 'http' | 'https'; file: string }[];
};
type ProposedArtifact = {
  id: string;
  name: string;
  slug: string;
  kind: ArtifactKind;
  relativePath?: string;
  description?: string;
};
type Evidence = { commitSha?: string; files: string[]; notes: string[] };
type RepositoryEvidence = {
  repositoryId: string;
  name: string;
  branch?: string;
  commitSha?: string;
  files: string[];
  status: 'READ' | 'UNAVAILABLE';
};
type Draft = GraphFlowExpansion &
  Evidence & {
    kind: 'DRAFT';
    proposedService?: ProposedService;
    proposedArtifacts: ProposedArtifact[];
  };
type Proposal =
  | Draft
  | (Evidence & { kind: 'ADVICE'; answer: string; repositoryEvidence?: RepositoryEvidence[] });

export function ProjectAIAssistant({
  project,
  user,
  scope,
}: {
  project: ProjectDetail;
  user: User;
  scope: ProjectScope;
}) {
  const [mode, setMode] = useState<'DRAFT' | 'ADVICE'>('ADVICE');
  const [repositoryId, setRepository] = useState('');
  const [ref, setRef] = useState<SimplifiedGitRef>();
  const [serverIds, setServers] = useState<string[]>([]);
  const [serviceMode, setServiceMode] = useState('');
  const [environmentSetId, setEnvironmentSet] = useState('');
  const [instructions, setInstructions] = useState('');
  const [proposal, setProposal] = useState<Proposal>();
  const [includeAddresses, setIncludeAddresses] = useState(false);
  const [busy, setBusy] = useState<'propose' | 'apply'>();
  const [error, setError] = useState('');
  const canUse = !project.archived && user.role !== 'VIEWER';
  const targets = useBatchTargetResources(canUse);
  const sets = useProjectEnvironmentSets(project.id, canUse);
  const path = `/projects/${project.id}/execution-graph`;

  async function propose(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (!canUse || busy || (!instructions.trim() && !repositoryId && mode === 'ADVICE')) return;
    setError('');
    setProposal(undefined);
    setBusy('propose');
    try {
      setProposal(
        await post<Proposal>(path + '/ai-draft', {
          mode,
          instructions: instructions.trim() || undefined,
          repositoryId: repositoryId || undefined,
          ref: repositoryId ? ref : undefined,
          serverIds,
          environmentSetId: environmentSetId || undefined,
          serviceId: serviceMode && serviceMode !== 'new' ? serviceMode : undefined,
          suggestService: mode === 'DRAFT' && serviceMode === 'new',
        }),
      );
    } catch (cause) {
      setError(message(cause));
    } finally {
      setBusy(undefined);
    }
  }

  async function apply(draft: Draft) {
    if (!canUse || busy) return;
    setError('');
    setBusy('apply');
    try {
      const graph = await api<GraphDocument>(path);
      if (!graph.draft.canvas || graph.draft.canvas.model !== 'FLOW_V2')
        throw new Error('请先在执行图中建立可编辑的简化草稿。');
      const suggestion = draft.proposedService;
      let proposedService;
      if (suggestion) {
        const { ports, ...fields } = suggestion;
        const generated =
          includeAddresses && serverIds.length
            ? (
                await Promise.all(
                  ports.map(({ port, protocol }) =>
                    generateServiceAddresses(project.id, serverIds, protocol, port),
                  ),
                )
              ).flat()
            : [];
        const addresses = new Map(generated.map(({ name, url }) => [url, { name, url }]));
        proposedService = { ...fields, addresses: [...addresses.values()] };
      }
      const result = await post<{ startId: string }>(path + '/ai-draft/apply', {
        expectedRevision: graph.revision,
        canvas: { ...draft.canvas, nodes: placeFlowTemplate(graph.draft.canvas, draft.canvas) },
        proposedService,
        proposedArtifacts: draft.proposedArtifacts,
      });
      navigate(
        graphWorkbenchPath(project.id, {
          ...scope,
          pane: 'draft',
          node: result.startId,
          flow: result.startId,
        }),
      );
    } catch (cause) {
      setError(message(cause));
    } finally {
      setBusy(undefined);
    }
  }

  function changeInput(update: () => void) {
    update();
    setProposal(undefined);
    setError('');
    setIncludeAddresses(false);
  }

  return (
    <div className="workbench-stack project-ai-assistant">
      <Section title="项目 AI 助手" body="compact">
        {canUse ? (
          <form className="project-ai-form" onSubmit={propose}>
            <fieldset disabled={Boolean(busy)} className="project-ai-fields">
              <div className="form-grid">
                <Field label="用途">
                  <select
                    value={mode}
                    onChange={(event) =>
                      changeInput(() => {
                        const next = event.target.value === 'DRAFT' ? 'DRAFT' : 'ADVICE';
                        setMode(next);
                        if (next === 'ADVICE' && serviceMode === 'new') setServiceMode('');
                      })
                    }
                  >
                    <option value="ADVICE">项目管理问答</option>
                    <option value="DRAFT">生成执行链</option>
                  </select>
                </Field>
                <Field label="重点仓库（可选）">
                  <select
                    value={repositoryId}
                    onChange={(event) =>
                      changeInput(() => {
                        setRepository(event.target.value);
                        setRef(undefined);
                      })
                    }
                  >
                    <option value="">由项目上下文决定</option>
                    {project.repositories.map(({ id, name }) => (
                      <option key={id} value={id}>
                        {name}
                      </option>
                    ))}
                  </select>
                </Field>
                {repositoryId && (
                  <GraphFieldValue
                    project={project}
                    field={{ id: 'git-ref', name: 'Git 版本', type: 'GIT_REF' }}
                    value={ref}
                    change={(value) =>
                      changeInput(() => setRef(value as SimplifiedGitRef | undefined))
                    }
                    disabled={Boolean(busy)}
                    scope={{ repositoryId }}
                    useRepositoryDefault
                  />
                )}
                <div className="project-ai-targets">
                  <BatchTargetPicker
                    label="重点服务器（可选）"
                    resources={targets}
                    selection={{ serverIds }}
                    onChange={({ serverIds = [] }) => changeInput(() => setServers(serverIds))}
                    disabled={Boolean(busy)}
                    maxServers={20}
                    fixedServers
                  />
                </div>
                <Field label="变量集合（可选）">
                  <select
                    value={environmentSetId}
                    onChange={(event) => changeInput(() => setEnvironmentSet(event.target.value))}
                  >
                    <option value="">使用项目公共变量</option>
                    {sets.data?.map(({ id, name }) => (
                      <option key={id} value={id}>
                        {name}
                      </option>
                    ))}
                  </select>
                </Field>
                <Field label="关联服务（可选）">
                  <select
                    value={serviceMode}
                    onChange={(event) => changeInput(() => setServiceMode(event.target.value))}
                  >
                    <option value="">使用项目资源上下文</option>
                    {mode === 'DRAFT' && <option value="new">允许建议新服务</option>}
                    {project.services.map(({ id, name }) => (
                      <option key={id} value={id}>
                        {name}
                      </option>
                    ))}
                  </select>
                </Field>
              </div>
              <Field label="需求说明">
                <textarea
                  rows={4}
                  maxLength={1500}
                  value={instructions}
                  onChange={(event) => changeInput(() => setInstructions(event.target.value))}
                  placeholder={
                    mode === 'DRAFT'
                      ? '例如，构建前端目录和后端镜像，并定义所需产物'
                      : '例如，仓库 A 和仓库 B 分别是什么项目？'
                  }
                />
              </Field>
            </fieldset>
            <div className="heading-actions">
              <button
                type="submit"
                className="button primary"
                disabled={
                  Boolean(busy) ||
                  (!instructions.trim() &&
                    !repositoryId &&
                    (mode === 'ADVICE' || project.repositories.length !== 1))
                }
              >
                <Sparkles size={16} aria-hidden="true" />{' '}
                {busy === 'propose' ? '正在分析…' : mode === 'DRAFT' ? '生成方案' : '发送问题'}
              </button>
            </div>
            <ErrorBanner error={sets.error} retry={sets.reload} />
            <ErrorBanner error={error} />
          </form>
        ) : (
          <p className="field-note">项目 AI 助手由管理员或运维人员在活动项目中使用。</p>
        )}
      </Section>
      {proposal && (
        <Section title={proposal.kind === 'DRAFT' ? '执行链方案' : '项目建议'} body="compact">
          <div className="project-ai-proposal">
            {proposal.kind === 'DRAFT' ? (
              <>
                <ol className="project-ai-steps">
                  {proposal.canvas.nodes.map((node) => (
                    <li key={node.id}>
                      <strong>{node.name}</strong>{' '}
                      <span className="tag">{graphNodeTypeLabel(node)}</span>
                      {[node.build?.installCommand, node.build?.buildCommand, node.shell?.command]
                        .filter(Boolean)
                        .map((command, index) => (
                          <pre key={index}>{command}</pre>
                        ))}
                    </li>
                  ))}
                </ol>
                {proposal.proposedService && (
                  <div>
                    <strong>新建服务 · {proposal.proposedService.name}</strong>
                    {serverIds.length > 0 && proposal.proposedService.ports.length > 0 && (
                      <label className="checkbox-row">
                        <input
                          type="checkbox"
                          checked={includeAddresses}
                          disabled={Boolean(busy)}
                          onChange={(event) => setIncludeAddresses(event.target.checked)}
                        />
                        为选定服务器生成访问地址
                      </label>
                    )}
                  </div>
                )}
                {proposal.proposedArtifacts.length > 0 && (
                  <div>
                    <strong>新建产物</strong>
                    <ul>
                      {proposal.proposedArtifacts.map(({ id, name, slug, kind, relativePath }) => (
                        <li key={id}>
                          {name} · <code>{slug}</code> · {artifactKindLabel(kind)}
                          {relativePath && (
                            <>
                              {' '}
                              · <code>{relativePath}</code>
                            </>
                          )}
                        </li>
                      ))}
                    </ul>
                  </div>
                )}
              </>
            ) : (
              <p className="project-ai-answer">{proposal.answer}</p>
            )}
            {proposal.notes.length > 0 && (
              <ul>
                {proposal.notes.map((note, index) => (
                  <li key={index}>{note}</li>
                ))}
              </ul>
            )}
            {proposal.kind === 'ADVICE' && proposal.repositoryEvidence?.length ? (
              <details>
                <summary>仓库证据 · {proposal.repositoryEvidence.length} 个仓库</summary>
                <ul>
                  {proposal.repositoryEvidence.map(
                    ({ repositoryId, name, branch, commitSha, files, status }) => (
                      <li key={repositoryId}>
                        <strong>{name}</strong>
                        {branch && (
                          <>
                            {' '}
                            · <code>{branch}</code>
                          </>
                        )}
                        {commitSha && (
                          <>
                            {' '}
                            · <code>{commitSha.slice(0, 12)}</code>
                          </>
                        )}
                        {status === 'UNAVAILABLE'
                          ? ' · 未能读取'
                          : files.length > 0 && (
                              <ul>
                                {files.map((file) => (
                                  <li key={file}>
                                    <code>{file}</code>
                                  </li>
                                ))}
                              </ul>
                            )}
                      </li>
                    ),
                  )}
                </ul>
              </details>
            ) : (
              proposal.files.length > 0 && (
                <details>
                  <summary>
                    仓库证据
                    {proposal.commitSha && (
                      <>
                        {' '}
                        · <code>{proposal.commitSha.slice(0, 12)}</code>
                      </>
                    )}
                  </summary>
                  <ul>
                    {proposal.files.map((file) => (
                      <li key={file}>
                        <code>{file}</code>
                      </li>
                    ))}
                  </ul>
                </details>
              )
            )}
            {proposal.kind === 'DRAFT' && (
              <button
                type="button"
                className="button primary"
                disabled={Boolean(busy)}
                onClick={() => void apply(proposal)}
              >
                <Check size={16} aria-hidden="true" />{' '}
                {busy === 'apply' ? '正在保存…' : '创建资源并加入草稿'}
              </button>
            )}
          </div>
        </Section>
      )}
    </div>
  );
}
