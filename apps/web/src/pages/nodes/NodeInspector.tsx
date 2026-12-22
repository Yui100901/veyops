import { useState } from 'react';
import { message, post, useResource } from '../../api';
import { InlineEditor } from '../../InlineEditor';
import { Confirm, ErrorBanner, Loading, RefreshButton } from '../../components';
import { SingleControl } from './NodeActions';
import { RelatedResources } from '../../ResourceReferences';
import { ResourceLogs } from '../resources/ResourceLogs';
import { EventTimeline } from '../resources/ResourceEvents';
import { NodeReports } from './NodeReports';
import { NodeRoutes } from './NodeRoutes';
import { NodeAccess } from './NodeAccess';
import { BindingEditor, BindingList } from './Bindings';
import { NodeForm, type Upgrade } from './NodeForm';
import { useNodeImpact, type NodeImpact } from './NodeImpact';
import {
  findTemplate,
  refKey,
  type Binding,
  type Catalog,
  type NodeDetail,
  type Template,
} from './model';

export function NodeInspector({
  id,
  catalog,
  admin,
  enabled,
  onClose,
  reload,
}: {
  id: string;
  catalog: Catalog;
  admin: boolean;
  enabled: string[];
  onClose: () => void;
  reload: () => void;
}) {
  const path = '/nodes/' + encodeURIComponent(id);
  const detail = useResource<NodeDetail>(path);
  const [view, setView] = useState<'main' | 'edit' | 'bind' | 'upgrade'>('main');
  const [binding, setBinding] = useState<Binding>();
  const [upgrade, setUpgrade] = useState<Upgrade>();
  const [check, setCheck] = useState<'pause' | 'remove'>();
  const [error, setError] = useState('');
  const [busy, setBusy] = useState(false);
  const impact = useNodeImpact();
  const node = detail.data;
  const template = node && findTemplate(catalog, node);
  if (detail.loading || !node || !template)
    return (
      <InlineEditor title="节点详情" onClose={onClose}>
        {detail.loading ? (
          <Loading />
        ) : (
          <ErrorBanner
            error={detail.error || '类型已变化，请刷新目录。'}
            retry={() => {
              void detail.reload();
              reload();
            }}
          />
        )}
      </InlineEditor>
    );
  const versions = catalog.types.filter(
    (t) => t.id === node.typeId && t.state === 'PUBLISHED' && t.version > node.typeVersion,
  );
  const next = versions.find((t) => t.version === upgrade?.toVersion);
  const editAllowed = admin && node.state !== 'REMOVED';
  const paused = node.state === 'PAUSED';
  function back() {
    setView('main');
    setUpgrade(undefined);
    setError('');
    setBinding(undefined);
  }
  function saved(updated: NodeDetail) {
    detail.setData(updated);
    back();
    setCheck(undefined);
    reload();
  }
  async function preview(t: Template) {
    setBusy(true);
    setError('');
    try {
      setUpgrade(
        await post<Upgrade>(path + '/upgrade-preview', {
          typeVersion: t.version,
          expectedRevision: node?.revision,
        }),
      );
      setView('upgrade');
    } catch (e) {
      setError(message(e));
    } finally {
      setBusy(false);
    }
  }
  async function apply() {
    if (!node || busy) return;
    setCheck(undefined);
    setBusy(true);
    setError('');
    try {
      if (check === 'remove') {
        const query = '?expectedRevision=' + node.revision;
        const p = await post<NodeImpact>(path + '/remove-preview' + query);
        if (
          await impact.submit(
            path + query,
            { method: 'DELETE' },
            p.groups.length || p.confirmationRequired ? p : undefined,
          )
        ) {
          reload();
          onClose();
        }
      } else {
        const body = { expectedRevision: node.revision, state: paused ? 'ACTIVE' : 'PAUSED' };
        const p = await post<NodeImpact>(path + '/impact', body);
        const updated = await impact.submit<NodeDetail>(
          path,
          { method: 'PATCH', body: JSON.stringify(body) },
          p.groups.length || p.confirmationRequired ? p : undefined,
        );
        if (updated) saved(updated);
      }
    } catch (e) {
      setError(message(e));
    } finally {
      setBusy(false);
    }
  }
  const actions = { node, catalog, onClose: back, onSaved: saved };
  return (
    <InlineEditor
      title={node.name}
      description={
        node.categoryName +
        ' / ' +
        node.typeName +
        ' v' +
        node.typeVersion +
        ' · 修订 ' +
        node.revision
      }
      onClose={view === 'main' ? onClose : back}
      wide
      busy={busy}
    >
      {impact.dialog}
      {check && (
        <Confirm
          title={check === 'remove' ? '移除节点' : paused ? '恢复节点' : '暂停节点'}
          description={
            check === 'remove'
              ? '移除「' + node.name + '」后将退出所在分组，历史记录保留。'
              : paused
                ? '恢复节点后，已暂停的计划仍需单独确认。'
                : '暂停后保留分组成员，但不再接受新操作。'
          }
          onClose={() => setCheck(undefined)}
          onConfirm={() => void apply()}
          destructive={check === 'remove'}
        />
      )}
      {view === 'edit' && editAllowed ? (
        <NodeForm {...actions} template={template} />
      ) : view === 'bind' && editAllowed ? (
        <BindingEditor {...actions} old={binding} />
      ) : view === 'upgrade' && editAllowed && next && upgrade ? (
        <>
          <div className="form-body">
            <h3>
              升级预览 · v{node.typeVersion} → v{next.version}
            </h3>
            <div className="node-note">
              <p>
                接入字段 · {template.fields.map((f) => f.label).join('、') || '无'} →{' '}
                {next.fields.map((f) => f.label).join('、') || '无'}
              </p>
              <p>
                默认能力 · {upgrade.defaultsBefore.map(refKey).join('、') || '无'} →{' '}
                {upgrade.defaultsAfter.map(refKey).join('、') || '无'}
              </p>
              <p>实例增配与明确关闭的能力会保留。请检查新字段，已移除的属性将不再保存。</p>
            </div>
          </div>
          <NodeForm {...actions} template={next} upgrade={upgrade} />
        </>
      ) : (
        <div className="form-body">
          <div className="node-line">
            <div className="node-actions">
              <span className={'node-badge ' + node.state}>
                {paused ? '已暂停' : node.state === 'REMOVED' ? '已移除' : '启用中'}
              </span>
              {enabled.includes('actions') && <SingleControl node={node} />}
              {node.typeId === 'server' && (
                <a className="text-link" href={'#/servers?serverId=' + id}>
                  服务器详情与监控
                </a>
              )}
              {editAllowed && (
                <>
                  <button className="button secondary small" onClick={() => setView('edit')}>
                    编辑节点
                  </button>
                  <button className="button secondary small" onClick={() => setCheck('pause')}>
                    {paused ? '恢复节点' : '暂停节点'}
                  </button>
                  <button className="text-button" onClick={() => setCheck('remove')}>
                    移除节点
                  </button>
                </>
              )}
            </div>
            <RefreshButton
              onClick={() => {
                void detail.reload();
                reload();
              }}
            />
          </div>
          <ErrorBanner error={error || detail.error} />
          {template.state === 'DISABLED' && (
            <div className="node-note">类型版本已停用，原配置保留。请核对可升级的版本。</div>
          )}
          <dl className="node-properties">
            <div>
              <dt>节点 ID</dt>
              <dd>{node.id}</dd>
            </div>
            <div>
              <dt>节点组</dt>
              <dd>{node.groups.map((g) => g.name).join('、') || '未分组'}</dd>
            </div>
            <div>
              <dt>标签</dt>
              <dd>{node.tags.join('、') || '无'}</dd>
            </div>
            <div>
              <dt>说明</dt>
              <dd>{node.description || '无'}</dd>
            </div>
            {template.fields.map((f) => (
              <div key={f.key}>
                <dt>{f.label}</dt>
                <dd>
                  {f.type === 'credential'
                    ? '通过凭据中心管理'
                    : node.properties[f.key] === undefined
                      ? '未填写'
                      : String(node.properties[f.key]) + (f.unit ?? '')}
                </dd>
              </div>
            ))}
          </dl>
          <RelatedResources target={{ module: 'nodes', kind: 'NODE', id }} />
          {enabled.includes('telemetry') && <NodeReports node={node} />}
          {enabled.includes('logs') && (
            <ResourceLogs
              key={node.id + '/logs'}
              url={path + '/logs'}
              bindings={node.bindings}
              modules={enabled}
              admin={admin}
            />
          )}
          {enabled.includes('events') && (
            <EventTimeline key={node.id} url={'/nodes/' + node.id + '/events'} />
          )}
          {editAllowed && versions.length > 0 && (
            <div className="node-actions">
              可升级版本
              {versions.map((t) => (
                <button
                  className="button secondary small"
                  key={t.version}
                  onClick={() => void preview(t)}
                  disabled={busy}
                >
                  预览升级至 v{t.version}
                </button>
              ))}
            </div>
          )}
          <div className="node-line">
            <h3>实例能力 · {node.bindings.length}</h3>
            {editAllowed && node.typeId !== 'server' && (
              <button className="button secondary small" onClick={() => setView('bind')}>
                添加能力
              </button>
            )}
          </div>
          <BindingList
            node={node}
            edit={
              editAllowed
                ? (b) => {
                    setBinding(b);
                    setView('bind');
                  }
                : undefined
            }
          />
          {editAllowed && node.bindings.length > 0 && (
            <NodeRoutes
              key={node.revision}
              node={node}
              refresh={() => {
                void detail.reload();
                reload();
              }}
            />
          )}
          {editAllowed &&
            enabled.includes('https') &&
            node.typeId !== 'server' &&
            node.bindings.length > 0 && (
              <NodeAccess
                key={node.bindings.map((b) => b.protocol).join(',')}
                node={node}
                refresh={() => {
                  void detail.reload();
                  reload();
                }}
              />
            )}
        </div>
      )}
    </InlineEditor>
  );
}
