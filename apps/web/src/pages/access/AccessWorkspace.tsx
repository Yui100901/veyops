import type { Recovery } from './DeploymentOutcome';
import { ScopedVersionPicker, VersionReceipt, type ScopedVersion } from './ScopedVersionPicker';
import {
  ParameterControl,
  ParameterReceipt,
  needsParameter,
} from '../execution-graph/EntryParameters';
import type { RuntimeInput } from '../execution-graph/simplified-flow';
import { useState } from 'react';
import { Play, Terminal } from 'lucide-react';
import { formatTime, message, post, refreshResourceLists, useResource } from '../../api';
import {
  Empty,
  ErrorBanner,
  Field,
  Form,
  Loading,
  Modal,
  PageHeader,
  RefreshButton,
  Section,
  Status,
} from '../../components';
import type { User } from '../../models';
import { graphKey } from '../execution-graph/execution-graph-definition';
import type {
  ReleaseEnvironment,
  Resource,
  ResourceCatalog,
  ResourceScope,
} from './resource-access';
import { resourceName } from './resource-access';
import {
  Baseline,
  type DeploymentBaseline,
  ReleaseApprovals,
  UnknownDeployments,
} from './ReleaseApprovals';

interface Run {
  id: string;
  projectId: string;
  flowId: string;
  serverId: string;
  environmentId: string;
  version: number;
  status: string;
  createdAt: number;
}

type Workspace = ResourceCatalog & { scope: ResourceScope; runs: Run[] };
type Completed = (notice: string) => void;

export default function AccessWorkspace({ user }: { user: User }) {
  const workspace = useResource<Workspace>('/access/workspace');
  const [recovery, setRecovery] = useState<Recovery>();
  const [running, setRunning] = useState<ReleaseEnvironment>();
  const [command, setCommand] = useState<Resource>();
  const [notice, setNotice] = useState('');
  const data = workspace.data;
  const operator = user.role !== 'VIEWER';
  const complete: Completed = (info) => {
    setNotice(info);
    setRecovery(undefined);
    setRunning(undefined);
    setCommand(undefined);
    refreshResourceLists('/access/approvals');
    void workspace.reload();
  };
  return (
    <>
      <PageHeader
        title={user.restricted ? '我的工作台' : '发布审批'}
        description={
          user.restricted
            ? '仅展示当前账号获准使用的资源。需要调整范围时请联系管理员。'
            : '从发布环境选择入口并核对计划。受保护的发布需要另一名成员审批。'
        }
        action={
          <>
            {user.role === 'ADMIN' && (
              <a className="button secondary" href="#/settings/users">
                管理发布环境
              </a>
            )}
            <RefreshButton
              onClick={() => refreshResourceLists('/access/workspace', '/access/approvals')}
            />
          </>
        }
      />
      <ErrorBanner error={workspace.error} retry={workspace.reload} />
      {notice && (
        <p className="success-notice" role="status">
          {notice}
        </p>
      )}
      {user.role === 'ADMIN' && !user.restricted && <UnknownDeployments />}
      {operator && (
        <ReleaseApprovals
          userId={user.id}
          onChange={workspace.reload}
          onReapply={(id, restore) => {
            const env = data?.environments.find((item) => item.id === id);
            if (env && (!data?.scope.restricted || data.scope.runEnvironmentIds.includes(id))) {
              if (
                restore &&
                !data?.projects
                  .find((p) => p.id === env.projectId)
                  ?.flows.some((flow) => env.flowIds.includes(flow.id) && flow.deployOnly)
              ) {
                setNotice('请先配置并授权使用历史产物的仅部署入口。');
                return;
              }
              setRecovery(restore);
              setRunning(env);
            } else setNotice('发布环境或授权已变化，请刷新工作台并联系管理员。');
          }}
        />
      )}
      {workspace.loading && <Loading />}
      {data && (
        <>
          <Section title="发布环境" subtitle="执行前请核对已发布的版本、入口和目标服务器。">
            {!data.environments.length ? (
              <Empty
                title="暂无可用发布环境"
                description="环境需要同时授予项目、服务器及环境访问权限。"
              />
            ) : (
              <div className="access-grid">
                {data.environments.map((env) => {
                  const project = data.projects.find((p) => p.id === env.projectId);
                  return (
                    <article className="access-environment" key={env.id}>
                      <small>{project?.name}</small>
                      <h3>
                        {env.name}
                        {env.protected && <span className="tag">需审批</span>}
                      </h3>
                      <dl>
                        <dt>入口</dt>
                        <dd>
                          {env.flowIds
                            .map((id) => resourceName(project?.flows ?? [], id))
                            .join('、') || '暂无入口'}
                        </dd>
                        <dt>服务器</dt>
                        <dd>
                          {env.serverIds.map((id) => resourceName(data.servers, id)).join('、') ||
                            '暂无服务器'}
                        </dd>
                      </dl>
                      {operator &&
                      (!data.scope.restricted || data.scope.runEnvironmentIds.includes(env.id)) ? (
                        <button
                          className="button primary"
                          disabled={!env.flowIds.length || !env.serverIds.length}
                          onClick={() => setRunning(env)}
                        >
                          <Play size={15} />
                          选择入口
                        </button>
                      ) : project?.flows.some(
                          (flow) => env.flowIds.includes(flow.id) && flow.artifactInputs?.length,
                        ) ? (
                        <button className="button secondary" onClick={() => setRunning(env)}>
                          查看版本
                        </button>
                      ) : (
                        <span className="tag">只读</span>
                      )}
                    </article>
                  );
                })}
              </div>
            )}
          </Section>
          {user.restricted && (
            <Section title="项目和服务器" body="regular">
              <div className="access-resources">
                <div>
                  <h3>项目 · {data.projects.length}</h3>
                  {data.projects.length ? (
                    data.projects.map((p) => (
                      <div className="access-item" key={p.id}>
                        {p.name}
                      </div>
                    ))
                  ) : (
                    <small>尚未授权项目</small>
                  )}
                </div>
                <div>
                  <h3>服务器 · {data.servers.length}</h3>
                  {data.servers.length ? (
                    data.servers.map((server) => (
                      <div className="access-item" key={server.id}>
                        <span>{server.name}</span>
                        {operator && data.scope.commandServerIds.includes(server.id) && (
                          <button className="text-button" onClick={() => setCommand(server)}>
                            <Terminal size={15} />
                            临时命令
                          </button>
                        )}
                      </div>
                    ))
                  ) : (
                    <small>尚未授权服务器</small>
                  )}
                </div>
              </div>
            </Section>
          )}
          <Section title="我的运行记录" action={<RefreshButton onClick={workspace.reload} />}>
            {data.runs.length ? (
              <div className="table-scroll">
                <table>
                  <thead>
                    <tr>
                      <th>时间</th>
                      <th>项目 / 环境</th>
                      <th>入口</th>
                      <th>服务器</th>
                      <th>状态</th>
                    </tr>
                  </thead>
                  <tbody>
                    {data.runs.map((run) => {
                      const project = data.projects.find((p) => p.id === run.projectId);
                      return (
                        <tr key={run.id}>
                          <td>{formatTime(run.createdAt)}</td>
                          <td>
                            {project?.name} / {resourceName(data.environments, run.environmentId)}
                          </td>
                          <td>
                            {resourceName(project?.flows ?? [], run.flowId)} · v{run.version}
                            <small className="cell-sub">{run.id}</small>
                          </td>
                          <td>{resourceName(data.servers, run.serverId)}</td>
                          <td>
                            <Status value={run.status} />
                          </td>
                        </tr>
                      );
                    })}
                  </tbody>
                </table>
              </div>
            ) : (
              <p>暂无运行记录。</p>
            )}
          </Section>
          {running && (
            <RunDialog
              readOnly={
                !operator ||
                (data.scope.restricted && !data.scope.runEnvironmentIds.includes(running.id))
              }
              catalog={data}
              env={running}
              recovery={recovery}
              onClose={() => {
                setRunning(undefined);
                setRecovery(undefined);
              }}
              onSubmitted={complete}
            />
          )}
          {command && (
            <CommandDialog
              server={command}
              onClose={() => setCommand(undefined)}
              onSubmitted={complete}
            />
          )}
        </>
      )}
    </>
  );
}

type ActionProps = { onClose: () => void; onSubmitted: Completed };
interface Preview {
  runtimeInputs?: RuntimeInput[];
  baseline?: DeploymentBaseline;
  artifactFingerprints?: string[];
  protected: boolean;
  artifactIds?: string[];
  commitShas?: string[];
  configurationHash: string;
  steps: string[];
}

function RunDialog({
  recovery,
  readOnly,
  catalog,
  env,
  onClose,
  onSubmitted,
}: ActionProps & {
  recovery?: Recovery;
  readOnly: boolean;
  env: ReleaseEnvironment;
  catalog: ResourceCatalog;
}) {
  const project = catalog.projects.find((p) => p.id === env.projectId);
  const flows =
    project?.flows.filter((f) => env.flowIds.includes(f.id) && (!recovery || f.deployOnly)) ?? [];
  const servers = catalog.servers.filter((s) => env.serverIds.includes(s.id));
  const [flowId, setFlow] = useState(
    recovery && flows.some((f) => f.id === recovery.flowId)
      ? recovery.flowId
      : flows.length === 1
        ? flows[0].id
        : '',
  );
  const [serverId, setServer] = useState(
    recovery?.serverId ?? (servers.length === 1 ? servers[0].id : ''),
  );
  const flow = flows.find((f) => f.id === flowId);
  const [value, setValue] = useState('');
  const [reason, setReason] = useState('');
  const [artifacts, setArtifacts] = useState<Record<string, ScopedVersion | undefined>>({});
  const [args, setArgs] = useState<Record<string, string | boolean | undefined>>({});
  const parameters = Object.fromEntries(
    (flow?.artifactInputs ?? []).flatMap(({ parameterId: id }) =>
      artifacts[id] ? [[id, artifacts[id].id]] : [],
    ),
  );
  const invalidArtifacts =
    flow?.parameters?.some((p) => needsParameter(p, args[p.key])) ||
    flow?.artifactInputs?.some(
      (input) => (recovery || input.required) && !artifacts[input.parameterId],
    );
  const [preview, setPreview] = useState<Preview & { key: string }>();
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  async function submit() {
    if (readOnly) {
      onClose();
      return;
    }
    if (busy || !flow || !serverId || invalidArtifacts || (preview?.protected && !reason.trim()))
      return;
    setError('');
    setBusy(true);
    const plan = {
      environmentId: env.id,
      flowId,
      serverId,
      version: flow.version,
      inputs: {
        value: value || undefined,
        parameters: {
          ...parameters,
          ...Object.fromEntries(
            (flow.parameters ?? [])
              .filter((p) => args[p.key] !== undefined)
              .map((p) => ['input:' + p.key, args[p.key]]),
          ),
        },
      },
    };
    try {
      if (!preview) {
        const result = await post<Preview>('/access/preview', plan);
        setPreview({ ...result, key: graphKey('access') });
      } else {
        const body = {
          ...plan,
          expectedConfigurationHash: preview.configurationHash,
          idempotencyKey: preview.key,
        };
        if (preview.protected) {
          const result = await post<{ id: string }>('/access/approvals', {
            ...body,
            reason: reason.trim(),
          });
          onSubmitted(`已提交发布申请 ${result.id}。审批通过后，请在「我的申请」中确认执行。`);
        } else {
          const result = await post<{ runId: string }>('/access/run', body);
          onSubmitted(`已提交运行 ${result.runId}。请在运行记录中刷新状态。`);
        }
      }
    } catch (err) {
      setError(message(err));
    } finally {
      setBusy(false);
    }
  }
  return (
    <Modal
      wide
      title={
        readOnly
          ? '查看版本'
          : preview
            ? preview.protected
              ? '申请发布'
              : '确认运行'
            : '选择发布入口'
      }
      description={`${project?.name} / ${env.name}`}
      busy={busy}
      onClose={onClose}
    >
      <Form
        onCancel={onClose}
        onSubmit={(e) => {
          e.preventDefault();
          void submit();
        }}
        submit={
          readOnly
            ? '关闭'
            : preview
              ? preview.protected
                ? '提交审批'
                : '确认运行'
              : '预览执行计划'
        }
        submitDisabled={
          !readOnly &&
          (!flow || !serverId || invalidArtifacts || (preview?.protected && !reason.trim()))
        }
        busy={busy}
        error={error}
      >
        {recovery && (
          <p className="access-review">
            回滚预览仅列出已验证版本。请核对入口、目标和原件，重新预览并按环境要求提交审批。
          </p>
        )}
        <Field label="执行入口">
          <select
            required={!readOnly}
            value={flowId}
            disabled={busy || !!preview}
            onChange={(e) => {
              setArgs({});
              setArtifacts({});
              setValue('');
              setFlow(e.target.value);
            }}
          >
            <option value="">选择入口</option>
            {flows.map((f) => (
              <option key={f.id} value={f.id}>
                {f.name} · v{f.version}
              </option>
            ))}
          </select>
        </Field>
        <Field label="执行服务器">
          <select
            required={!readOnly}
            value={serverId}
            disabled={!!recovery || busy || !!preview}
            onChange={(e) => {
              setServer(e.target.value);
              setArtifacts({});
            }}
          >
            <option value="">选择服务器</option>
            {servers.map((s) => (
              <option key={s.id} value={s.id}>
                {s.name}
              </option>
            ))}
          </select>
        </Field>
        {!preview &&
          !readOnly &&
          flow?.parameters?.map((p) => (
            <ParameterControl
              key={p.key}
              param={p}
              disabled={busy}
              value={args[p.key]}
              change={(v) => setArgs({ ...args, [p.key]: v })}
            />
          ))}
        {!readOnly && (
          <Field label="条件值（可选）">
            <input
              value={value}
              maxLength={500}
              disabled={busy || !!preview}
              onChange={(e) => setValue(e.target.value)}
            />
          </Field>
        )}
        {flow &&
          serverId &&
          !preview &&
          flow.artifactInputs?.map((input) => (
            <ScopedVersionPicker
              recovery={!!recovery}
              key={JSON.stringify([flowId, flow.version, serverId, input.parameterId])}
              envId={env.id}
              flow={flow}
              input={input}
              serverId={serverId}
              readOnly={readOnly}
              value={artifacts[input.parameterId]}
              change={(item) => setArtifacts({ ...artifacts, [input.parameterId]: item })}
              disabled={busy}
            />
          ))}
        {readOnly && flow && !flow.artifactInputs?.length && <p>该入口没有供选择的历史版本。</p>}
        {preview && (
          <>
            {Object.values(artifacts).map(
              (item, index) => item && <VersionReceipt key={index} item={item} />,
            )}
            {preview.protected && (
              <Field
                label="变更说明"
                hint="申请自提交起 24 小时内有效。请勿填写凭据、敏感参数或脚本。"
              >
                <textarea
                  rows={3}
                  required
                  maxLength={500}
                  disabled={busy}
                  value={reason}
                  onChange={(e) => setReason(e.target.value)}
                />
              </Field>
            )}
            <div className="access-review">
              {preview.baseline && (
                <p>
                  部署基线 · <Baseline value={preview.baseline} />
                </p>
              )}
              {!!preview.artifactFingerprints?.length && (
                <p>目标产物指纹 · {preview.artifactFingerprints.join('、')}</p>
              )}
              <ParameterReceipt inputs={preview.runtimeInputs} />
              <strong>执行步骤</strong>
              <ol>
                {preview.steps.map((step, i) => (
                  <li key={i}>{step}</li>
                ))}
              </ol>
              {!!preview.commitShas?.length && <p>提交 SHA · {preview.commitShas.join('、')}</p>}
              {!!preview.artifactIds?.length && <p>产物 ID · {preview.artifactIds.join('、')}</p>}
              {preview.protected && <small>配置摘要 · {preview.configurationHash}</small>}
            </div>
            <button
              className="text-button"
              type="button"
              disabled={busy}
              onClick={() => {
                setPreview(undefined);
                setReason('');
                setError('');
              }}
            >
              返回修改并重新预览
            </button>
          </>
        )}
      </Form>
    </Modal>
  );
}

function CommandDialog({ server, onClose, onSubmitted }: ActionProps & { server: Resource }) {
  const [command, setCommand] = useState('');
  const [confirmed, setConfirmed] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  async function execute() {
    if (!command.trim() || !confirmed || busy) return;
    setBusy(true);
    setError('');
    try {
      const result = await post<{ id: string }>('/commands/execute', {
        serverIds: [server.id],
        confirmed: true,
        command,
        strategy: 'SEQUENTIAL',
        failurePolicy: 'STOP',
      });
      onSubmitted(`已向 ${server.name} 提交命令，任务编号 ${result.id}。`);
    } catch (err) {
      setError(message(err));
    } finally {
      setBusy(false);
    }
  }
  return (
    <Modal
      title="临时命令"
      description={`目标服务器为 ${server.name}。请勿在命令中填写密码或密钥。`}
      onClose={onClose}
      busy={busy}
    >
      <Form
        onCancel={onClose}
        onSubmit={(e) => {
          e.preventDefault();
          void execute();
        }}
        submit="执行命令"
        submitDisabled={!command.trim() || !confirmed}
        busy={busy}
        error={error}
      >
        <Field label="命令内容">
          <textarea
            required
            autoComplete="off"
            rows={6}
            maxLength={65536}
            disabled={busy}
            value={command}
            onChange={(e) => {
              setCommand(e.target.value);
              setConfirmed(false);
            }}
          />
        </Field>
        <label className="checkbox-row">
          <input
            type="checkbox"
            required
            disabled={busy}
            checked={confirmed}
            onChange={(event) => setConfirmed(event.target.checked)}
          />
          我已确认命令内容和目标服务器
        </label>
      </Form>
    </Modal>
  );
}
