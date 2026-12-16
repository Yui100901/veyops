import {
  branchLabel,
  effectiveNodeType,
  type GraphFlowExpansion,
  type GraphNode,
} from '../execution-graph/execution-graph-definition';
import { simplifiedArtifactSourceLabels } from '../execution-graph/simplified-flow';

import { tagRuleLabel } from '../execution-graph/editor/graph-trigger-model';

interface DraftTrigger {
  name: string;
  flowId: string;
  kind: 'WEBHOOK' | 'CRON' | 'UPSTREAM' | 'API';
  cronMode?: 'RUN' | 'POLL';
  cron?: string;
  timeZone?: string;
  webhookProtocol?: string;
  tagPattern?: string;
  ref?: string;
  upstreamFlowId?: string;
  upstreamStatus?: 'SUCCESS' | 'FAILED' | 'ANY';
  buildOnFirstObservation?: boolean;
}

export interface AgentGraphDefinition extends GraphFlowExpansion {
  triggers?: DraftTrigger[];
  artifactSlugs?: Record<string, string>;
  trackedBranches?: { repositoryId: string; branch: string; commitSha: string }[];
  notes?: string[];
  templateAdvice?: {
    name: string;
    reason: string;
    bindings?: string[];
    pending?: string[];
    runtimeTarget?: boolean;
    canRepair?: boolean;
    changed?: string;
    parameters?: {
      repositoryId?: string;
      buildCommand?: string;
      deployCommand?: string;
      triggers?: DraftTrigger[];
      artifactInputs?: { artifactDefinitionId: string; source: string }[];
    };
  };
  requirements?: {
    kind: string;
    scope: string;
    label: string;
    status: 'SATISFIED' | 'MISSING' | 'PENDING' | 'UNVERIFIED';
    evidence?: string[];
    detail?: string;
  }[];
}

function ruleDescription(rule: DraftTrigger, nodes: GraphNode[]) {
  switch (rule.kind) {
    case 'WEBHOOK':
      return [
        rule.webhookProtocol === 'GITEA' ? 'Gitea 推送' : 'Webhook',
        rule.tagPattern ? tagRuleLabel(rule.tagPattern) : rule.ref,
      ];
    case 'CRON':
      return [
        rule.cronMode === 'POLL' ? '轮询源码' : '定时运行',
        rule.ref,
        rule.cron,
        rule.timeZone,
        rule.buildOnFirstObservation ? '首次检测时构建' : '',
      ];
    case 'UPSTREAM': {
      const source = nodes.find((node) => node.id === rule.upstreamFlowId);
      const status = { SUCCESS: '成功', FAILED: '失败', ANY: '结束' };
      return [
        '上游' + status[rule.upstreamStatus ?? 'SUCCESS'],
        source?.name ?? rule.upstreamFlowId,
      ];
    }
    case 'API':
      return ['API 调用'];
  }
}

function DraftStep({ node, definition }: { node: GraphNode; definition: AgentGraphDefinition }) {
  const { nodes, edges } = definition.canvas;
  const kind = effectiveNodeType(node);
  const split = kind === 'PARALLEL' || kind === 'CONDITION';
  const branches = split ? edges.filter((edge) => edge.from === node.id) : [];
  const commands = [node.build?.installCommand, node.build?.buildCommand, node.shell?.command];
  const slug = (id: string) => definition.artifactSlugs?.[id] ?? id;
  return (
    <li className={kind === 'START' ? 'agent-draft-start' : undefined}>
      <strong>{node.name}</strong>
      {node.start?.execution?.serverIds?.length ? (
        <div>目标服务器 · {node.start.execution.serverIds.join('、')}</div>
      ) : node.start ? (
        <div>运行时选择服务器</div>
      ) : null}
      {node.start?.release?.serviceId && <div>交付服务 · {node.start.release.serviceId}</div>}
      {node.start?.sources?.map(({ id, ref, repositoryId }) => {
        const tracked = definition.trackedBranches?.find(
          (item) => item.repositoryId === repositoryId,
        );
        return (
          <div key={id}>
            {ref?.kind === 'COMMIT'
              ? '固定提交 ' + ref.value.slice(0, 12)
              : ref?.kind === 'BRANCH'
                ? '分支 ' + ref.value
                : ref?.kind === 'TAG'
                  ? '标签 ' + ref.value
                  : '默认分支'}
            {tracked && ' · 分析时的提交 ' + tracked.commitSha.slice(0, 12)}
          </div>
        );
      })}
      {node.start?.environmentEntries?.map((entry) =>
        entry.kind === 'FILE' ? (
          <div key={entry.sourceId + ':' + entry.path}>
            变量文件 · 主仓库 <code>{entry.path}</code>
          </div>
        ) : null,
      )}
      {node.start?.artifacts?.map(({ artifactDefinitionId, source, artifactId }) => (
        <div key={artifactDefinitionId}>
          {simplifiedArtifactSourceLabels[source ?? 'CURRENT']} ·{' '}
          <code>{slug(artifactDefinitionId)}</code>
          {artifactId && <span title={artifactId}> · {artifactId.slice(0, 12)}</span>}
        </div>
      ))}
      {branches.map(({ to, when }, i) => {
        const target = nodes.find((item) => item.id === to);
        const route = node.branch?.cases.find((entry) => when === 'CASE:' + entry.id);
        return (
          <div key={to}>
            {kind === 'PARALLEL'
              ? '并行分支 ' + (i + 1)
              : (route?.value ?? branchLabel(when, node))}
            {' → '}
            {target?.name}
          </div>
        );
      })}
      {node.build?.repoPath && (
        <div>
          工作目录 · <code>{node.build.repoPath}</code>
        </div>
      )}
      {node.shell?.directory && (
        <div>
          工作目录 · <code>{node.shell.directory}</code>
        </div>
      )}
      {node.build?.dockerfilePath && (
        <div>
          Dockerfile · <code>{node.build.dockerfilePath}</code>
        </div>
      )}
      {commands.map((command, i) => command && <pre key={i}>{command}</pre>)}
      {node.finish?.artifacts?.map(({ artifactDefinitionId, buildNodeId }) => (
        <div key={artifactDefinitionId}>
          登记 · <code>{slug(artifactDefinitionId)}</code>
          {buildNodeId && ' ← ' + nodes.find(({ id }) => id === buildNodeId)?.name}
        </div>
      ))}
    </li>
  );
}

export function AgentGraphPreview({ definition }: { definition: AgentGraphDefinition }) {
  const {
    canvas,
    triggers = [],
    notes = [],
    templateAdvice: advice,
    requirements: checks = [],
  } = definition;
  const requirements = checks.filter((r) => r.kind !== 'SCRIPT');
  const states = {
    SATISFIED: '已满足',
    MISSING: '未满足',
    PENDING: '待确认',
    UNVERIFIED: '待验证',
  };
  const gaps = requirements.filter((r) => r.status !== 'SATISFIED').length;
  return (
    <div className="agent-draft-preview">
      <div className="agent-draft-summary">
        {canvas.endpoints.length} 条执行流 · {canvas.nodes.length} 个节点
        {triggers.length ? ' · ' + triggers.length + ' 条触发规则' : ''}
      </div>
      {advice && (
        <section aria-label="模板与资源" className="agent-draft-rules">
          <strong>{advice.name}</strong>
          <div>{advice.reason}</div>
          {advice.bindings?.map((label) => (
            <div key={label}>{label}</div>
          ))}
          {advice.pending?.map((label) => (
            <p key={label} className="agent-draft-note">
              {label}
            </p>
          ))}
          {advice.changed && <div>本次仅调整 {advice.changed}，其他参数沿用原草稿。</div>}
        </section>
      )}
      {requirements.length > 0 && (
        <details open={gaps > 0}>
          <summary>
            明确要求 · 已满足 {requirements.length - gaps}/{requirements.length}
            {gaps > 0 ? ' · 请核对差异' : ''}
          </summary>
          <ol>
            {requirements.map((r, i) => (
              <li key={i} className={r.status === 'SATISFIED' ? undefined : 'agent-draft-note'}>
                <strong>
                  {states[r.status] ?? '待复核'} · {r.scope}
                </strong>
                <div>{r.label}</div>
                {r.detail && <div>{r.detail}</div>}
                {r.evidence?.length ? (
                  <div>
                    依据 ·{' '}
                    {r.evidence
                      .map((id) => canvas.nodes.find((n) => n.id === id)?.name ?? id)
                      .join('、')}
                  </div>
                ) : null}
              </li>
            ))}
          </ol>
        </details>
      )}
      {checks
        .filter((r) => r.kind === 'SCRIPT')
        .map((r) => (
          <p key={r.kind} className="agent-draft-note">
            脚本待验证 · {r.detail}
          </p>
        ))}
      {notes.map((note) => (
        <p key={note} className="agent-draft-note">
          {note}
        </p>
      ))}
      {triggers.length > 0 && (
        <section className="agent-draft-rules" aria-label="拟创建的触发规则">
          <strong>触发规则 · 采用后暂停</strong>
          {triggers.map((rule, i) => (
            <div key={i}>
              <b>{rule.name}</b> → {canvas.nodes.find(({ id }) => id === rule.flowId)?.name}
              <div>{ruleDescription(rule, canvas.nodes).filter(Boolean).join(' · ')}</div>
            </div>
          ))}
          <p>
            发布后请在触发器管理中检查并启用。
            {triggers.some(({ kind }) => kind === 'WEBHOOK') &&
              '在触发器管理中保存 Webhook 时生成密钥。'}
          </p>
        </section>
      )}
      <details open={canvas.nodes.length < 9}>
        <summary>查看节点与命令</summary>
        <ol>
          {canvas.nodes.map((node) => (
            <DraftStep key={node.id} node={node} definition={definition} />
          ))}
        </ol>
      </details>
    </div>
  );
}
