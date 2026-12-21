import { useState } from 'react';
import { api, message, useResource } from '../../api';
import { Modal, Loading, Form, ErrorBanner } from '../../components';
import { ResourceSelect } from '../execution-graph/editor/ExecutionGraphFields';
import {
  resourceName,
  type ReleaseEnvironment,
  type ResourceCatalog,
  type Resource,
} from './resource-access';

interface Rule {
  flowId: string;
  definitionId: string;
  sourceServerId?: string;
  sourceFlowId?: string;
  deliver: boolean;
}
interface Policy {
  rules: Rule[];
  revision: string;
  environmentRevision: string;
  version: number;
  definitions: Resource[];
  inputs: Pick<Rule, 'flowId' | 'definitionId'>[];
}

export function SourceDialog({
  env,
  catalog,
  onClose,
}: {
  env: ReleaseEnvironment;
  catalog: ResourceCatalog;
  onClose: () => void;
}) {
  const path = '/access/artifact-sources/' + env.id;
  const policy = useResource<Policy>(path);
  const [draft, setDraft] = useState<Rule[]>();
  const [error, setError] = useState('');
  const [busy, setBusy] = useState(false);
  const data = policy.data;
  const project = catalog.projects.find((p) => p.id === env.projectId);
  const flows = project?.flows ?? [];
  const rules = draft ?? data?.rules ?? [];
  const inputs = data?.inputs ?? [];
  const invalid = rules.some(
    (r) =>
      (!r.sourceServerId && !r.sourceFlowId) ||
      !inputs.some((i) => i.flowId === r.flowId && i.definitionId === r.definitionId),
  );
  function patch(index: number, change: Partial<Rule>) {
    setDraft(rules.map((item, i) => (i === index ? { ...item, ...change } : item)));
  }
  async function save() {
    if (!data || invalid || busy || !draft) return;
    setBusy(true);
    setError('');
    try {
      const { version, environmentRevision, revision } = data;
      await api(path, {
        method: 'PUT',
        body: JSON.stringify({ rules, revision, version, environmentRevision }),
      });
      onClose();
    } catch (err) {
      setError(message(err));
    } finally {
      setBusy(false);
    }
  }
  return (
    <Modal
      busy={busy}
      title="产物来源"
      description={[project?.name, env.name].join(' / ')}
      onClose={onClose}
      wide
    >
      <ErrorBanner error={policy.error} retry={policy.reload} />
      {policy.loading && <Loading />}
      {data && (
        <Form
          onCancel={onClose}
          onSubmit={(e) => {
            e.preventDefault();
            void save();
          }}
          error={error}
          busy={busy}
          submitDisabled={invalid || !draft || JSON.stringify(data.rules) === JSON.stringify(rules)}
        >
          <p>
            可见此环境的成员可查看授权版本。交付还需运行权限。此处只授权当前项目已登记的产物，不开放来源主机、凭据或工作区。
          </p>
          <small>
            未配置的入口和产物仅允许环境内已授权主机。配置后以该产物的来源列表为准。修改会使使用此环境产物的旧预览及待执行申请失效。
          </small>
          {rules.map((rule, index) => {
            const definitions = data.definitions.filter((d) =>
              inputs.some((i) => i.flowId === rule.flowId && i.definitionId === d.id),
            );
            return (
              <fieldset key={index} className="access-versions">
                <legend>来源 {index + 1}</legend>
                <ResourceSelect
                  label="交付入口"
                  options={flows.filter((f) => inputs.some((i) => i.flowId === f.id))}
                  value={rule.flowId}
                  disabled={busy}
                  required
                  change={(v) => patch(index, { flowId: v ?? '', definitionId: '' })}
                />
                <ResourceSelect
                  label="产物定义"
                  options={definitions}
                  value={rule.definitionId}
                  required
                  disabled={busy}
                  change={(v) => patch(index, { definitionId: v ?? '' })}
                />
                <ResourceSelect
                  label="来源构建入口"
                  options={flows}
                  value={rule.sourceFlowId}
                  disabled={busy}
                  empty="不限入口"
                  change={(sourceFlowId) => patch(index, { sourceFlowId })}
                />
                <ResourceSelect
                  label="来源服务器"
                  options={catalog.servers}
                  value={rule.sourceServerId}
                  disabled={busy}
                  empty="不限服务器"
                  change={(sourceServerId) => patch(index, { sourceServerId })}
                />
                <small>至少限定一项来源。两项同时指定时须全部匹配。</small>
                <label className="checkbox-row">
                  <input
                    type="checkbox"
                    disabled={busy}
                    checked={rule.deliver}
                    onChange={(e) => patch(index, { deliver: e.target.checked })}
                  />
                  允许交付至 {resourceName(flows, rule.flowId)}
                </label>
                <button
                  type="button"
                  className="text-button danger-text"
                  disabled={busy}
                  onClick={() => setDraft(rules.filter((_, i) => i !== index))}
                >
                  移除此来源
                </button>
              </fieldset>
            );
          })}
          {inputs.length ? (
            <button
              type="button"
              className="button secondary"
              disabled={busy || rules.length >= 100}
              onClick={() => setDraft([...rules, { ...inputs[0]!, deliver: false }])}
            >
              添加来源
            </button>
          ) : (
            <p>当前环境没有已发布的历史产物输入。</p>
          )}
        </Form>
      )}
    </Modal>
  );
}
