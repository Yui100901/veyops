import { useState } from 'react';
import { Play, Plus } from 'lucide-react';
import { api, message, useResource } from '../../../api';
import { ErrorBanner, Loading, RefreshButton, Status } from '../../../components';
import type { ProjectDetail } from '../../../models';
import { EventTriggers } from './EventTriggers';
import { ExecutionGraphTriggerDetails } from './ExecutionGraphTriggerDetails';
import { ExecutionGraphTriggerEditor } from './ExecutionGraphTriggerEditor';
import {
  tagRuleLabel,
  triggerChoice,
  triggerChoices,
  triggerDate,
  triggerRequest,
  triggerSourceName,
  type TriggerFlow,
  type TriggerPreflight,
  type TriggerRule,
} from './graph-trigger-model';
import './execution-graph-triggers.css';

export function ExecutionGraphTriggers({
  path,
  project,
  startId,
  latestVersion,
  flows,
  canManage,
  canInvoke,
  canPause = canManage,
  manualHref,
  onPrepareDraft,
  issueHref,
  onRun,
}: {
  path: string;
  project: ProjectDetail;
  startId: string;
  latestVersion: number | null;
  flows: TriggerFlow[];
  canManage: boolean;
  canInvoke: boolean;
  canPause?: boolean;
  manualHref?: string;
  onPrepareDraft?: () => Promise<number>;
  issueHref?: (issue: NonNullable<TriggerPreflight['issue']>) => string;
  onRun: (id: string) => void;
}) {
  const rulesPath = path + '/triggers';
  const rules = useResource<TriggerRule[]>(rulesPath, 8000);
  const [editing, setEditing] = useState<TriggerRule | 'create'>();
  const [selected, setSelected] = useState<string>();
  const [saved, setSaved] = useState<TriggerRule>();
  const [error, setError] = useState('');
  const [pausing, setPausing] = useState<string>();
  const manual = flows.find((f) => f.id === startId)?.allowedSources?.includes('MANUAL') ?? true;
  const scopedRules = rules.data?.filter(({ flowId }) => flowId === startId) ?? [];
  const displayed =
    saved && !scopedRules.some(({ id }) => id === saved.id) ? [...scopedRules, saved] : scopedRules;
  const rule = displayed.find(({ id }) => id === selected);

  async function pause(rule: TriggerRule) {
    if (pausing) return;
    setPausing(rule.id);
    setError('');
    try {
      await api<TriggerRule>(rulesPath + '/' + rule.id, {
        method: 'PATCH',
        body: JSON.stringify(triggerRequest(rule, false)),
      });
      await rules.reload();
    } catch (err) {
      setError(message(err));
    } finally {
      setPausing(undefined);
    }
  }

  function choose(id: string) {
    setSelected(selected === id ? undefined : id);
    if (saved?.secret) setSaved({ ...saved, secret: undefined });
  }

  return (
    <section className="graph-start-rules graph-properties" aria-label="触发器管理">
      <header className="heading-actions graph-trigger-heading">
        <h4>触发器管理</h4>
        <div className="heading-actions">
          <RefreshButton onClick={rules.reload} />
          {canManage && !editing && (
            <button
              type="button"
              className="button primary small"
              onClick={() => setEditing('create')}
            >
              <Plus size={16} /> 添加触发规则
            </button>
          )}
        </div>
      </header>
      {(canManage || canInvoke) && (
        <div className="graph-trigger-manual">
          <div className="graph-trigger-manual-summary">
            <strong>{manual ? '手动运行' : '已禁用手动运行'}</strong>
            <small>
              {!manual
                ? '仅允许开始节点配置的来源。'
                : latestVersion
                  ? '当前发布版 v' + latestVersion
                  : '发布可运行的执行流后可手动运行。'}
            </small>
          </div>
          {manual && canInvoke && latestVersion && manualHref && (
            <a className="button secondary small" href={manualHref}>
              <Play size={15} /> 前往运行
            </a>
          )}
        </div>
      )}
      {canManage && (
        <EventTriggers
          path={path}
          entry={startId}
          flows={flows}
          onRun={onRun}
          latestVersion={latestVersion}
        />
      )}
      <ErrorBanner error={rules.error || error} />
      {!latestVersion && canManage && (
        <p className="field-note">可以先保存触发规则草稿。发布执行流后再预检并启用。</p>
      )}
      {editing && canManage && (
        <ExecutionGraphTriggerEditor
          key={editing === 'create' ? 'create' : editing.id}
          path={rulesPath}
          project={project}
          startId={startId}
          latestVersion={latestVersion}
          rule={editing === 'create' ? undefined : editing}
          flows={flows}
          issueHref={issueHref}
          onPrepareDraft={onPrepareDraft}
          onCancel={() => setEditing(undefined)}
          onSaved={(next) => {
            setSaved(next);
            setSelected(next.id);
            setEditing(undefined);
            void rules.reload();
          }}
        />
      )}
      {rules.loading ? (
        <Loading />
      ) : displayed.length > 0 ? (
        <ul className="graph-start-rule-list">
          {displayed.map((item) => (
            <li key={item.id} className="graph-properties">
              <div className="heading-actions">
                <strong>{item.name}</strong>
                {item.requiresAuthorization ? (
                  <Status value="NEEDS_ATTENTION" />
                ) : (
                  <Status value={item.enabled ? 'ACTIVE' : 'DISABLED'} />
                )}
              </div>
              {item.requiresAuthorization && (
                <p className="field-note">
                  旧版规则待重新授权，自动触发已停止。请管理员编辑规则，核对目标和凭据后预检并保存。
                </p>
              )}
              <small className="cell-detail">
                {triggerChoices[triggerChoice(item)]}
                {item.pushFilter && ' · 分支和路径过滤'}
                {item.tagPattern && ' · ' + tagRuleLabel(item.tagPattern)}
                {item.enabled && item.version ? ' · 跟随当前发布版 v' + item.version : ''}
              </small>
              {(item.resolvedRepositoryId || item.repositoryId) && (
                <small className="cell-detail">
                  {triggerSourceName(project, item.resolvedRepositoryId || item.repositoryId)}
                  {item.resolvedRef || item.ref ? ' · ' + (item.resolvedRef || item.ref) : ''}
                </small>
              )}
              {!item.requiresAuthorization && item.nextAt && (
                <small className="cell-detail">
                  {triggerChoice(item) === 'POLL' ? '下次检查' : '下次运行'} ·{' '}
                  {triggerDate(item.nextAt, item.timeZone ?? undefined)}
                  {item.timeZone ? ' · ' + item.timeZone : ''}
                </small>
              )}
              {item.observation?.lastCheckedAt && (
                <small className="cell-detail">
                  最近检查 ·{' '}
                  {triggerDate(item.observation.lastCheckedAt, item.timeZone ?? undefined)}
                  {item.observation.commitSha && (
                    <>
                      {' '}
                      · <code>{item.observation.commitSha}</code>
                    </>
                  )}
                </small>
              )}
              {item.observation?.error && <ErrorBanner error={item.observation.error} />}
              <div className="heading-actions">
                <button
                  type="button"
                  className="button secondary small"
                  aria-expanded={selected === item.id}
                  onClick={() => choose(item.id)}
                >
                  {selected === item.id ? '收起事件' : '接收设置与事件'}
                </button>
                {canManage && (
                  <button
                    type="button"
                    className="button secondary small"
                    onClick={() => setEditing(item)}
                  >
                    {item.enabled ? '编辑' : '配置与启用'}
                  </button>
                )}
                {canPause && item.enabled && (
                  <button
                    type="button"
                    className="button secondary small"
                    disabled={Boolean(pausing)}
                    onClick={() => void pause(item)}
                  >
                    {pausing === item.id ? '暂停中…' : '暂停'}
                  </button>
                )}
              </div>
            </li>
          ))}
        </ul>
      ) : (
        !editing && <p className="graph-trigger-empty">暂无定时、推送、上游或 API 规则。</p>
      )}
      {rule && (
        <ExecutionGraphTriggerDetails
          key={rule.id + ':' + rule.kind + ':' + (rule.webhookProtocol ?? '')}
          path={rulesPath + '/' + rule.id}
          rule={rule}
          project={project}
          initialSecret={saved?.id === rule.id ? saved.secret : undefined}
          canManage={canManage}
          canInvoke={canInvoke && !rule.requiresAuthorization}
          onRun={onRun}
          onChanged={() => void rules.reload()}
        />
      )}
    </section>
  );
}
