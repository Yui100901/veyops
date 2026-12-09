import { useRef, useState, type FormEvent } from 'react';
import { Confirm, ErrorBanner, Field } from '../../components';
import { ResourceCreateLink } from '../../ResourceCreateLink';
import { message, post, refreshResourceLists, useResource } from '../../api';
import type { Server, ServerGroup } from '../../models';
import { GroupedTargetPicker } from '../operations/CompactTargetPicker';
import type { TargetSelection } from '../operations/BatchTargets';
import type {
  ImageAction,
  RegistryConnection,
  SourceImage,
  SubmittedImageTask,
} from './image-types';

interface DeletionReview {
  review: string;
  canDelete: boolean;
  items: {
    serverId: string;
    imageId: string;
    reference: string;
    tags: string[];
    digests: string[];
    reasons: string[];
  }[];
}

const actionNames: Record<ImageAction, string> = {
  UNTAG: '移除本地标签',
  CREATE_CONTAINER: '创建容器',
  TAG: '添加本地标签',
  PUSH: '推送到仓库',
  PULL: '拉取镜像',
  MIGRATE: '迁移镜像',
  EXPORT: '导出镜像',
  DELETE: '删除镜像',
};

export function ImageOperationForm({
  operation,
  sourceServerId,
  images = [],
  references,
  registryId,
  servers,
  groups,
  onDone,
  onClose,
}: {
  operation: ImageAction;
  sourceServerId?: string;
  images?: SourceImage[];
  references?: string[];
  registryId?: string;
  servers: Server[];
  groups: ServerGroup[];
  onDone: (tasks: SubmittedImageTask[]) => void;
  onClose: () => void;
}) {
  const [containerName, setContainerName] = useState('');
  const [options, setOptions] = useState({ ports: '', volumes: '', env: '' });
  const [start, setStart] = useState(false);
  const [manual, setManual] = useState('');
  const [registry, setRegistry] = useState(registryId ?? '');
  const registries = useResource<RegistryConnection[]>(
    (operation === 'PULL' || operation === 'PUSH') && !registryId ? '/registries' : null,
  );
  const [destination, setDestination] = useState<'DOWNLOAD' | 'SERVER_DIRECTORY'>('DOWNLOAD');
  const [directory, setDirectory] = useState('');
  const [selection, setSelection] = useState<TargetSelection>({
    serverIds: operation === 'PULL' && sourceServerId ? [sourceServerId] : [],
  });
  const [confirm, setConfirm] = useState(false);
  const selectionKey = JSON.stringify(images);
  const [preview, setPreview] = useState<{ key: string; data: DeletionReview }>();
  const deletion =
    operation === 'DELETE' && preview?.key === selectionKey ? preview.data : undefined;
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  const sending = useRef(false);
  const refs = references ?? [...new Set(manual.split(/\s+/).filter(Boolean))];
  const targetIds = selection.serverIds ?? [];
  const count = operation === 'PULL' ? refs.length : images.length;
  const needsTargets = operation === 'MIGRATE' || operation === 'PULL';
  const serverExport = operation === 'EXPORT' && destination === 'SERVER_DIRECTORY';
  const eligible =
    operation === 'MIGRATE' ? servers.filter((s) => s.id !== sourceServerId) : servers;
  const eligibleIds = new Set(eligible.map((s) => s.id));
  const eligibleGroups = groups
    .map((g) => ({ ...g, serverIds: g.serverIds.filter((id) => eligibleIds.has(id)) }))
    .filter((g) => g.serverIds.length);
  const invalidTargets =
    (needsTargets && targetIds.length === 0) || targetIds.some((id) => !eligibleIds.has(id));
  const combinations = count * (needsTargets || serverExport ? Math.max(targetIds.length, 1) : 1);
  const limitError =
    count > 20
      ? '每次最多操作 20 个镜像。'
      : combinations > 100
        ? '镜像与目标的组合超过 100 项，请分批提交。'
        : '';
  const enabled =
    (operation !== 'CREATE_CONTAINER' ||
      (count === 1 && /^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,127}$/.test(containerName))) &&
    (operation !== 'TAG' || (count === 1 && !!manual.trim())) &&
    (operation !== 'PUSH' || !!registry) &&
    count > 0 &&
    !limitError &&
    !invalidTargets &&
    (!serverExport || !!directory.trim());
  const summary =
    operation === 'PULL' ? refs : images.map((image) => image.reference ?? image.imageId);
  async function previewDeletion() {
    if (!enabled || sending.current) return;
    sending.current = true;
    setBusy(true);
    setPreview(undefined);
    setError('');
    try {
      const data = await post<DeletionReview>('/images/operations/delete-preview', {
        operation,
        images,
      });
      setPreview({ key: selectionKey, data });
    } catch (err) {
      setError(message(err));
    } finally {
      sending.current = false;
      setBusy(false);
    }
  }
  async function send() {
    if (!enabled || sending.current || (operation === 'DELETE' && !deletion?.canDelete)) return;
    sending.current = true;
    setBusy(true);
    setError('');
    try {
      const body =
        operation === 'PULL'
          ? {
              operation,
              references: refs,
              targetServerIds: targetIds,
              ...(registry && { registryId: registry }),
            }
          : {
              operation,
              images,
              ...(deletion && { deleteReview: deletion.review }),
              ...(operation === 'CREATE_CONTAINER' && {
                container: {
                  name: containerName,
                  start,
                  ...Object.fromEntries(
                    Object.entries(options).map(([k, v]) => [k, v.split(/\r?\n/).filter(Boolean)]),
                  ),
                },
              }),
              ...(operation === 'TAG' && { newReference: manual.trim() }),
              ...(operation === 'PUSH' && { registryId: registry }),
              ...(operation === 'MIGRATE' && { targetServerIds: targetIds }),
              ...(operation === 'EXPORT' && {
                destination,
                ...(serverExport && {
                  directory: directory.trim(),
                  ...(targetIds.length && { targetServerIds: targetIds }),
                }),
              }),
            };
      const result = await post<{ tasks: SubmittedImageTask[] }>('/images/operations', body);
      onDone(result.tasks);
    } catch (err) {
      setPreview(undefined);
      setError(message(err));
    } finally {
      sending.current = false;
      setBusy(false);
    }
  }
  function submit(e: FormEvent) {
    e.preventDefault();
    if (operation === 'DELETE' && !deletion?.canDelete) void previewDeletion();
    else if (operation === 'PUSH' || operation === 'UNTAG') setConfirm(true);
    else void send();
  }
  return (
    <form onSubmit={submit} className="image-operation" aria-label={actionNames[operation]}>
      <h3>{actionNames[operation]}</h3>
      <fieldset disabled={busy}>
        {operation === 'PULL' && references === undefined ? (
          <Field label="镜像引用" hint="每行一个镜像名称与标签或摘要。">
            <textarea
              required
              rows={3}
              spellCheck={false}
              value={manual}
              onChange={(e) => setManual(e.target.value)}
              placeholder={'nginx:stable\nregistry.example.com/team/api:v2'}
            />
          </Field>
        ) : (
          <ul className="image-selection" aria-label="已选镜像">
            {summary.map((reference, i) => (
              <li key={images[i]?.imageId ?? reference}>
                <code>{reference}</code>
              </li>
            ))}
          </ul>
        )}
        {operation === 'CREATE_CONTAINER' && (
          <>
            <Field label="容器名称">
              <input
                required
                value={containerName}
                onChange={(e) => setContainerName(e.target.value)}
              />
            </Field>
            <label>
              <input type="checkbox" checked={start} onChange={(e) => setStart(e.target.checked)} />
              创建后启动
            </label>
            <details>
              <summary>端口、卷与环境变量</summary>
              {(
                [
                  ['ports', '端口（默认监听 127.0.0.1）', '8080:80/tcp 或 0.0.0.0:8080:80/tcp'],
                  ['volumes', '现有命名卷', 'app-data:/data:rw'],
                  ['env', '环境变量', 'NODE_ENV=production'],
                ] as const
              ).map(([key, label, placeholder]) => (
                <Field key={key} label={label} hint="每行一项">
                  <textarea
                    value={options[key]}
                    placeholder={placeholder}
                    onChange={(e) => setOptions({ ...options, [key]: e.target.value })}
                  />
                </Field>
              ))}
            </details>
          </>
        )}
        {operation === 'TAG' && (
          <Field label="新镜像标签">
            <input
              required
              value={manual}
              onChange={(e) => setManual(e.target.value)}
              placeholder="registry.example.com/team/app:v2"
            />
          </Field>
        )}
        {(operation === 'PULL' || operation === 'PUSH') && !registryId && (
          <div className="image-source-controls">
            <Field label={operation === 'PUSH' ? '目标仓库' : '认证仓库（可选）'}>
              <select value={registry} onChange={(e) => setRegistry(e.target.value)}>
                <option value="">
                  {operation === 'PUSH' ? '选择与本地标签匹配的 Registry' : '默认认证'}
                </option>
                {registries.data?.map((r) => (
                  <option key={r.id} value={r.id}>
                    {r.name} · {r.registryUrl}
                  </option>
                ))}
              </select>
            </Field>
            {!busy && (
              <ResourceCreateLink
                href="#/images/registries?new=registry"
                adminOnly
                onReturn={() => refreshResourceLists('/registries')}
              >
                添加镜像仓库
              </ResourceCreateLink>
            )}
          </div>
        )}
        <ErrorBanner error={registries.error} retry={registries.reload} />
        {operation === 'EXPORT' && (
          <Field label="导出位置">
            <select
              value={destination}
              onChange={(e) => setDestination(e.target.value as typeof destination)}
            >
              <option value="DOWNLOAD">系统下载</option>
              <option value="SERVER_DIRECTORY">服务器目录</option>
            </select>
          </Field>
        )}
        {(needsTargets || serverExport) && (
          <div className="image-target">
            <strong>{serverExport ? '保存服务器' : '目标服务器'}</strong>
            <GroupedTargetPicker
              label={serverExport ? '选择保存服务器' : '选择目标服务器'}
              servers={eligible}
              groups={eligibleGroups}
              selection={selection}
              onChange={setSelection}
              maxServers={20}
              fixedServers
              disabled={busy}
            />
            {serverExport && !targetIds.length && <small>保存到来源服务器</small>}
          </div>
        )}
        {serverExport && (
          <Field label="保存目录" required>
            <input
              required
              value={directory}
              placeholder="~/images"
              onChange={(e) => setDirectory(e.target.value)}
            />
          </Field>
        )}
        {deletion && (
          <section aria-label="删除影响" aria-live="polite">
            <h4>删除影响</h4>
            {deletion.items.map((item) => (
              <div key={item.serverId + item.imageId} className="form-field">
                <strong>
                  {servers.find((s) => s.id === item.serverId)?.name ?? item.serverId} ·{' '}
                  {item.reference}
                </strong>
                <code>{item.imageId}</code>
                {!!item.tags.length && <p>本地标签：{item.tags.join('、')}</p>}
                {!!item.digests.length && <p>仓库摘要：{item.digests.join('、')}</p>}
                {item.reasons.length ? (
                  <ul aria-label="阻止删除的引用">
                    {item.reasons.map((r) => (
                      <li key={r}>{r}</li>
                    ))}
                  </ul>
                ) : (
                  <p>未发现占用或保护。确认后将删除此本地镜像及其本地标签。</p>
                )}
              </div>
            ))}
            {!deletion.canDelete && (
              <p>本批存在无法删除的镜像。可以调整选择，或处理引用后重新检查。</p>
            )}
          </section>
        )}
        {operation === 'EXPORT' && !serverExport && (
          <p className="field-note">任务成功后，可在任务详情中下载压缩包。</p>
        )}
        <ErrorBanner error={limitError || (!confirm ? error : undefined)} />
        <div className="workbench-actions">
          <button
            type="submit"
            className={operation === 'DELETE' ? 'button danger' : 'button primary'}
            disabled={!enabled || busy}
          >
            {busy
              ? '处理中…'
              : operation === 'DELETE'
                ? deletion?.canDelete
                  ? '确认删除'
                  : deletion
                    ? '重新检查引用'
                    : '预览删除影响'
                : actionNames[operation]}
          </button>
          <button type="button" className="button secondary" onClick={onClose}>
            取消
          </button>
        </div>
      </fieldset>
      {confirm && (
        <Confirm
          destructive
          title={operation === 'UNTAG' ? '确认移除本地标签' : '确认推送镜像'}
          description={
            operation === 'UNTAG'
              ? '从来源服务器移除 ' + summary.join('、') + '。镜像必须保留其他标签。'
              : '将 ' + summary.join('、') + ' 推送到所选仓库，已有远端标签可能被更新。'
          }
          label={operation === 'UNTAG' ? '确认移除' : '确认推送'}
          busy={busy}
          error={error}
          onConfirm={() => void send()}
          onClose={() => !busy && setConfirm(false)}
        />
      )}
    </form>
  );
}

export function ImageTaskLinks({ tasks }: { tasks: SubmittedImageTask[] }) {
  if (!tasks.length) return null;
  return (
    <div className="image-task-links" role="status">
      <strong>已提交 {tasks.length} 个任务</strong>
      <ul>
        {tasks.map((task) => (
          <li key={task.id}>
            <a
              href={'#/tasks/' + encodeURIComponent(task.id)}
              className="text-link"
              title={task.reference}
            >
              {task.name}
            </a>
          </li>
        ))}
      </ul>
    </div>
  );
}
