import { useState } from 'react';
import { message, navigate, post, useResource } from '../../api';
import { Confirm, ErrorBanner, Field, Form, Loading, Modal, Section } from '../../components';
import type { ProjectDetail, User } from '../../models';
import {
  graphKey,
  type OperationValues,
  type ProjectOperation,
} from '../execution-graph/execution-graph-definition';
import type { SimplifiedPublicPlan } from '../execution-graph/simplified-flow';
import { OperationFields, OperationTargets } from '../execution-graph/OperationCallSettings';
import { ParameterReceipt } from '../execution-graph/EntryParameters';
import { projectGraphPath } from './project-workspace-route';
import { OperationEditor, type OperationItem } from './OperationEditor';
import './project-operations.css';

type Preview = {
  configurationHash: string;
  protected?: boolean;
  approvalBlockedReason?: string;
  plan: {
    flowName: string;
    version: number;
    simplified: SimplifiedPublicPlan;
    nodes: { nodeId: string; name: string; selected: boolean }[];
  };
};

function Invoke({
  operation: op,
  path,
  onClose,
}: {
  operation: ProjectOperation;
  path: string;
  onClose: () => void;
}) {
  const [args, change] = useState<{ parameters: OperationValues; sceneId?: string }>({
    parameters: {},
  });
  const [preview, review] = useState<Preview>();
  const [busy, wait] = useState(false);
  const [error, fail] = useState('');
  const [reason, explain] = useState('');
  const [key, setKey] = useState('');
  const [approval, setApproval] = useState('');
  const plan = preview?.plan;
  const pending = !!preview?.protected;
  async function submit() {
    wait(true);
    fail('');
    try {
      const data = { revision: op.revision, ...args };
      if (!preview) {
        const v = await post<Preview>(path + '/preview', data);
        review(v);
        setKey(graphKey('manual'));
      } else {
        const v = await post<{ id: string; status: string }>(path + '/run', {
          ...data,
          expectedConfigurationHash: preview.configurationHash,
          idempotencyKey: key,
          reason: pending ? reason : undefined,
        });
        if (pending) {
          setApproval(v.id);
          return;
        }
        onClose();
        navigate(projectGraphPath(op.projectId, { pane: 'history', run: v.id }));
      }
    } catch (e) {
      fail(message(e));
    } finally {
      wait(false);
    }
  }
  return (
    <Modal
      title={'调用 · ' + op.name}
      description={'锁定入口 ' + op.flowId + ' v' + op.version + ' · 操作修订 ' + op.revision}
      onClose={onClose}
      busy={busy}
    >
      {approval ? (
        <div className="graph-fields">
          <p role="status">申请已提交，独立审批通过后请由申请人执行。</p>
          <code>{approval}</code>
          <a className="button primary" href="#/approvals">
            查看发布审批
          </a>
        </div>
      ) : (
        <Form
          busy={busy}
          error={error}
          onCancel={onClose}
          submitDisabled={!!preview?.approvalBlockedReason}
          submit={!preview ? '预览调用' : pending ? '申请独立审批' : '确认调用'}
          onSubmit={(e) => {
            e.preventDefault();
            void submit();
          }}
        >
          <OperationFields
            operation={op}
            {...args}
            change={(parameters, sceneId) => {
              change({ parameters, sceneId });
              review(undefined);
              fail('');
            }}
            disabled={busy}
          />
          {plan && (
            <div className="operation-review">
              <strong>
                {plan.flowName} · v{plan.version}
              </strong>
              <p>
                {plan.nodes
                  .filter((n) => n.selected)
                  .map((n) => n.name)
                  .join(' → ')}
              </p>
              <p>
                {plan.simplified.serverName
                  ? '执行服务器 · ' + plan.simplified.serverName
                  : '平台执行'}
                {plan.simplified.scene
                  ? ' · ' +
                    plan.simplified.scene.name +
                    '（修订 ' +
                    plan.simplified.scene.revision +
                    '）'
                  : ''}
              </p>
              <ParameterReceipt inputs={plan.simplified.runtimeInputs} />
              <OperationTargets plan={plan.simplified} includeDevices />
              {pending && (
                <Field label="发布原因">
                  <textarea
                    required
                    maxLength={300}
                    value={reason}
                    onChange={(e) => explain(e.target.value)}
                  />
                </Field>
              )}
              <ErrorBanner error={preview.approvalBlockedReason} />
              <button
                type="button"
                className="text-button"
                onClick={() => {
                  review(undefined);
                  fail('');
                }}
              >
                重新预览
              </button>
            </div>
          )}
        </Form>
      )}
    </Modal>
  );
}

export default function ProjectOperations({
  project,
  user,
}: {
  project: ProjectDetail;
  user: User;
}) {
  const path = '/projects/' + project.id + '/workspace/operations';
  const list = useResource<OperationItem[]>(path);
  const [editing, edit] = useState<OperationItem | 'new'>();
  const [invoke, run] = useState<OperationItem>();
  const [disable, stop] = useState<OperationItem>();
  const [busy, wait] = useState(false);
  const [error, fail] = useState('');
  async function deactivate() {
    if (!disable) return;
    wait(true);
    fail('');
    try {
      await post(path + '/' + disable.id + '/disable', { expectedRevision: disable.revision });
      stop(undefined);
      await list.reload();
    } catch (e) {
      fail(message(e));
    } finally {
      wait(false);
    }
  }
  return (
    <Section
      title="项目操作"
      body="regular"
      action={
        user.role === 'ADMIN' ? (
          <button type="button" className="button primary small" onClick={() => edit('new')}>
            新建项目操作
          </button>
        ) : undefined
      }
    >
      <p className="field-note">
        操作锁定已发布的入口、版本和参数。升级或停用后，原有调用步骤需要重新选择操作。
      </p>
      <ErrorBanner error={list.error} retry={list.reload} />
      {!list.data && !list.error && <Loading />}
      {list.data?.length === 0 && (
        <p className="mini-empty">暂无可用操作。请先发布执行图，再选择一个入口。</p>
      )}
      {list.data?.map((op) => (
        <article key={op.id} className="operation-item">
          <div>
            <strong>{op.name}</strong>{' '}
            <span className="tag">{op.enabled ? '修订 ' + op.revision : '已停用'}</span>
            <p>{op.description}</p>
            <small>
              入口 {op.flowId} · v{op.version} ·{' '}
              {op.allowedSources.map((s) => (s === 'FLOW_CALL' ? '流程调用' : '手动')).join('、')} ·
              超时 {op.timeoutSeconds} 秒 · 并发 {op.maxConcurrent}
            </small>
            <details>
              <summary>参数与结果</summary>
              <p>
                操作标识 <code>{op.id}</code>
              </p>
              <p>
                参数 · {op.parameters?.map((p) => p.key + ' (' + p.kind + ')').join('、') || '无'}
              </p>
              <p>结果 · {Object.keys(op.outputs).join('、') || '运行状态'}</p>
              {op.spec?.callers?.map((c) => (
                <p key={c.projectId + c.flowId}>
                  允许调用 · {c.projectId} / {c.flowId}
                </p>
              ))}
            </details>
            {op.diagnostic && (
              <p className="field-note" role="alert">
                {op.diagnostic}
              </p>
            )}
          </div>
          <div className="workbench-actions">
            {op.canRun && (
              <button type="button" className="button primary small" onClick={() => run(op)}>
                预览并调用
              </button>
            )}
            {op.spec && (
              <button type="button" className="text-button" onClick={() => edit(op)}>
                {op.enabled ? '编辑' : '重新配置'}
              </button>
            )}
            {op.spec && op.enabled && (
              <button
                type="button"
                className="text-button danger"
                onClick={() => {
                  fail('');
                  stop(op);
                }}
              >
                停用
              </button>
            )}
          </div>
        </article>
      ))}
      {editing && (
        <OperationEditor
          path={path}
          project={project}
          user={user}
          initial={editing === 'new' ? undefined : editing}
          close={() => edit(undefined)}
          saved={list.reload}
        />
      )}
      {invoke && (
        <Invoke path={path + '/' + invoke.id} operation={invoke} onClose={() => run(undefined)} />
      )}
      {disable && (
        <Confirm
          title={'停用 ' + disable.name}
          description="停止新调用和未派发的工作，保留运行历史。已派发的操作仍需核实结果。"
          label="停用"
          onClose={() => stop(undefined)}
          onConfirm={() => void deactivate()}
          busy={busy}
          error={error}
          destructive
        />
      )}
    </Section>
  );
}
