import { CredentialUsage } from './CredentialUsage';
import { InlineEditor, useInlineEditor } from '../../InlineEditor';
import { useState } from 'react';
import type { FormEvent } from 'react';
import { KeyRound, Pencil, Plus } from 'lucide-react';
import { api, formatTime, message, remove, useResource } from '../../api';
import {
  Confirm,
  DeleteIconButton,
  Empty,
  ErrorBanner,
  Field,
  Form,
  Loading,
  PageHeader,
  Section,
  Status,
} from '../../components';
import type { Credential, User } from '../../models';
import { submittedForm, trimmedFormValue } from '../../form-data';

import {
  CredentialCreateForm,
  GitKeyBinding,
  isPrivateKey,
  credentialKinds,
  credentialLabels,
  isAccountCredential,
  readCredentialSecret,
} from './CredentialCreateForm';

export function CredentialsPage({ user }: { user: User }) {
  const resource = useResource<Credential[]>('/credentials');
  const [inspecting, setInspecting] = useInlineEditor<Credential>();
  const counts = useResource<Record<string, number>>('/credentials/usage-summary');
  const [creating, setCreating] = useInlineEditor<true>();
  const [managing, setManaging] = useInlineEditor<Credential>();
  const [deleting, setDeleting] = useState<Credential>();
  const [error, setError] = useState('');
  const [busy, setBusy] = useState(false);
  const [nameFilter, setNameFilter] = useState('');
  const [typeFilter, setTypeFilter] = useState('');
  const [statusFilter, setStatusFilter] = useState('');
  const credentials = resource.data ?? [];
  const nameQuery = nameFilter.trim().toLowerCase();
  const filtering = Boolean(nameQuery || typeFilter || statusFilter);
  const typeLabel = (item: Credential) => credentialLabels[item.type] ?? item.type;
  const types = [...new Set([...credentials.map(typeLabel), typeFilter].filter(Boolean))].sort(
    (a, b) => a.localeCompare(b, 'zh-CN'),
  );
  const visible = credentials.filter(
    (item) =>
      item.name.toLowerCase().includes(nameQuery) &&
      (!typeFilter || typeLabel(item) === typeFilter) &&
      (!statusFilter || item.status === statusFilter),
  );
  function clearFilters() {
    setNameFilter('');
    setTypeFilter('');
    setStatusFilter('');
  }
  async function deleteCredential() {
    if (!deleting) return;
    setBusy(true);
    setError('');
    try {
      await remove(`/credentials/${deleting.id}`);
      setDeleting(undefined);
      await resource.reload();
    } catch (err) {
      setError(message(err));
    } finally {
      setBusy(false);
    }
  }
  async function updateCredential(event: FormEvent<HTMLFormElement>) {
    const form = submittedForm(event);
    if (!managing) return;
    setBusy(true);
    setError('');
    const replacement = String(form.get('secret') ?? '');
    const payload: { name: string; status: string; secret?: Record<string, string> } = {
      name: trimmedFormValue(form, 'name'),
      status: trimmedFormValue(form, 'status'),
    };
    try {
      if (
        managing.type === 'GIT_SSH_KEY' &&
        !replacement &&
        ['hostKey', 'serverIds', 'hookUrl', 'sshUrl', 'passphrase'].some((k) => form.get(k))
      )
        throw new Error('调整 Git SSH 授权时请一并提供私钥和完整配置');
      if (replacement) payload.secret = readCredentialSecret(managing.type, form);
      await api(`/credentials/${managing.id}`, { method: 'PATCH', body: JSON.stringify(payload) });
      setManaging(undefined);
      if (replacement) setInspecting(managing);
      await Promise.all([resource.reload(), counts.reload()]);
    } catch (err) {
      setError(message(err));
    } finally {
      setBusy(false);
    }
  }
  return (
    <>
      <div className="editor-origin" hidden={Boolean(creating || managing || inspecting)}>
        <PageHeader
          eyebrow="SECURITY"
          title="凭据中心"
          description="安全保存认证信息，让资源通过引用使用凭据。"
          action={
            user.role === 'ADMIN' && (
              <>
                <a className="button secondary" href="#/nodes?tab=gateways">
                  受管网关
                </a>{' '}
                <button
                  className="button primary"
                  onClick={() => {
                    setError('');
                    setCreating(true);
                  }}
                >
                  <Plus size={17} />
                  创建凭据
                </button>
              </>
            )
          }
        />
        <ErrorBanner error={resource.error} retry={resource.reload} />
        <Section
          title="认证凭据"
          subtitle={
            resource.data &&
            (filtering
              ? `匹配 ${visible.length} 项，共 ${credentials.length} 项凭据`
              : `共 ${credentials.length} 项凭据`)
          }
        >
          {resource.data && (credentials.length > 0 || filtering) && (
            <div
              role="search"
              aria-label="筛选凭据"
              className="workbench-filterbar credentials-filterbar"
            >
              <Field label="凭据名称">
                <input
                  type="search"
                  placeholder="搜索名称"
                  value={nameFilter}
                  onChange={(e) => setNameFilter(e.target.value)}
                />
              </Field>
              <Field label="类型">
                <select value={typeFilter} onChange={(e) => setTypeFilter(e.target.value)}>
                  <option value="">全部类型</option>
                  {types.map((type) => (
                    <option key={type} value={type}>
                      {type}
                    </option>
                  ))}
                </select>
              </Field>
              <Field label="状态">
                <select value={statusFilter} onChange={(e) => setStatusFilter(e.target.value)}>
                  <option value="">全部状态</option>
                  <option value="ACTIVE">已启用</option>
                  <option value="DISABLED">已禁用</option>
                </select>
              </Field>
              <button
                type="button"
                className="button secondary small"
                disabled={!nameFilter && !typeFilter && !statusFilter}
                onClick={clearFilters}
              >
                清除筛选
              </button>
            </div>
          )}
          {resource.loading ? (
            <Loading />
          ) : !resource.data ? null : !credentials.length ? (
            <Empty
              icon={<KeyRound size={25} />}
              title="创建第一个安全凭据"
              description="添加 SSH 密码或私钥，即可用于连接服务器。只有管理员可以管理凭据。"
            />
          ) : !visible.length ? (
            <p role="status" className="mini-empty">
              没有符合筛选条件的凭据
            </p>
          ) : (
            <div className="table-scroll">
              <table>
                <thead>
                  <tr>
                    <th>凭据名称</th>
                    <th>类型</th>
                    <th>状态</th>
                    <th>可见使用方</th>
                    <th>创建时间</th>
                    <th />
                  </tr>
                </thead>
                <tbody>
                  {visible.map((item) => (
                    <tr key={item.id}>
                      <td>
                        <div className="table-name">
                          <span className="resource-avatar">
                            <KeyRound size={18} />
                          </span>
                          <strong>{item.name}</strong>
                        </div>
                      </td>
                      <td>{typeLabel(item)}</td>
                      <td>
                        <Status value={item.status} />
                      </td>
                      <td>
                        <button
                          type="button"
                          className="text-button"
                          onClick={() => setInspecting(item)}
                        >
                          查看使用位置
                          {counts.data?.[item.id] !== undefined ? ' · ' + counts.data[item.id] : ''}
                        </button>
                      </td>
                      <td className="muted">{formatTime(item.createdAt)}</td>
                      <td>
                        {user.role === 'ADMIN' && (
                          <div className="row-actions row-actions-end">
                            <button
                              className="text-button edit-action"
                              onClick={() => {
                                setError('');
                                setManaging(item);
                              }}
                            >
                              <Pencil size={13} />
                              管理
                            </button>
                            <DeleteIconButton
                              label={`删除凭据 ${item.name}`}
                              onClick={() => {
                                setError('');
                                setDeleting(item);
                              }}
                            />
                          </div>
                        )}
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          )}
        </Section>
      </div>
      {inspecting && (
        <InlineEditor title={inspecting.name} onClose={() => setInspecting(undefined)}>
          <CredentialUsage key={inspecting.id} id={inspecting.id} user={user} />
        </InlineEditor>
      )}
      {creating && (
        <CredentialCreateForm
          onClose={() => setCreating(undefined)}
          onCreated={() => void resource.reload()}
        />
      )}
      {managing && (
        <InlineEditor
          busy={busy}
          title="管理凭据"
          description="可以重命名、禁用或替换敏感内容，原有明文不会显示。"
          onClose={() => setManaging(undefined)}
        >
          <CredentialUsage key={managing.id} id={managing.id} user={user} />
          <Form
            onSubmit={updateCredential}
            busy={busy}
            error={error}
            submit="保存变更"
            onCancel={() => setManaging(undefined)}
          >
            <Field label="凭据名称" required>
              <input name="name" defaultValue={managing.name} required maxLength={100} autoFocus />
            </Field>
            <Field label="状态" hint="禁用后，引用此凭据的后续连接或任务将无法使用它。">
              <select name="status" defaultValue={managing.status}>
                <option value="ACTIVE">已启用</option>
                <option value="DISABLED">已禁用</option>
              </select>
            </Field>
            {credentialKinds.some((kind) => kind === managing.type) && (
              <>
                {isAccountCredential(managing.type) && (
                  <Field label="新用户名" hint="仅在同时替换密码时生效；原用户名不会回显。">
                    <input name="username" autoComplete="off" />
                  </Field>
                )}
                <Field
                  label={`替换${credentialLabels[managing.type]}（可选）`}
                  hint="留空表示保留原有敏感内容。"
                >
                  {isPrivateKey(managing.type) ? (
                    <textarea
                      name="secret"
                      rows={6}
                      className="mono"
                      autoComplete="off"
                      placeholder="粘贴新的私钥"
                      spellCheck={false}
                    />
                  ) : (
                    <input
                      name="secret"
                      type="password"
                      autoComplete="new-password"
                      placeholder="留空保留原值"
                    />
                  )}
                </Field>
                {managing.type === 'GIT_SSH_KEY' && <GitKeyBinding replace />}
                {isPrivateKey(managing.type) && (
                  <Field label="新私钥口令（可选）" hint="仅在同时替换私钥时生效。">
                    <input name="passphrase" type="password" autoComplete="new-password" />
                  </Field>
                )}
              </>
            )}
          </Form>
        </InlineEditor>
      )}
      {deleting && (
        <Confirm
          title="删除凭据？"
          description={`删除「${deleting.name}」。正在被服务器等资源引用的凭据无法删除。`}
          onClose={() => setDeleting(undefined)}
          onConfirm={deleteCredential}
          busy={busy}
          error={error}
          destructive
          label="删除凭据"
        />
      )}
    </>
  );
}
