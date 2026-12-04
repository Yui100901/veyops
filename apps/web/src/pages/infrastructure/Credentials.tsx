import { InlineEditor, useInlineEditor } from '../../InlineEditor';
import { useState } from 'react';
import type { FormEvent } from 'react';
import { KeyRound, Pencil, Plus, ShieldCheck } from 'lucide-react';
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
  credentialKinds,
  credentialLabels,
  isAccountCredential,
  readCredentialSecret,
} from './CredentialCreateForm';

export function CredentialsPage({ user }: { user: User }) {
  const resource = useResource<Credential[]>('/credentials');
  const [creating, setCreating] = useInlineEditor<true>();
  const [managing, setManaging] = useInlineEditor<Credential>();
  const [deleting, setDeleting] = useState<Credential>();
  const [error, setError] = useState('');
  const [busy, setBusy] = useState(false);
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
      if (replacement) payload.secret = readCredentialSecret(managing.type, form);
      await api(`/credentials/${managing.id}`, { method: 'PATCH', body: JSON.stringify(payload) });
      setManaging(undefined);
      await resource.reload();
    } catch (err) {
      setError(message(err));
    } finally {
      setBusy(false);
    }
  }
  return (
    <>
      <div className="editor-origin" hidden={Boolean(creating || managing)}>
        <PageHeader
          eyebrow="SECURITY"
          title="凭据中心"
          description="安全保存认证信息，让资源通过引用使用凭据。"
          action={
            user.role === 'ADMIN' && (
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
            )
          }
        />
        <ErrorBanner error={resource.error} retry={resource.reload} />
        <div className="security-banner">
          <span className="security-icon">
            <ShieldCheck size={25} />
          </span>
          <div>
            <h3>凭据在使用时解密，保存后不可查看明文</h3>
            <p>AES-256-GCM 加密 · 密钥保存在数据库之外 · 凭据引用检查</p>
          </div>
          <span className="small-tag">加密存储</span>
        </div>
        <Section title="认证凭据" subtitle={`共 ${resource.data?.length ?? 0} 项凭据`}>
          {resource.loading ? (
            <Loading />
          ) : !resource.data?.length ? (
            <Empty
              icon={<KeyRound size={25} />}
              title="创建第一个安全凭据"
              description="添加 SSH 密码或私钥，即可用于连接服务器。只有管理员可以管理凭据。"
              action={
                user.role === 'ADMIN' && (
                  <button className="button primary" onClick={() => setCreating(true)}>
                    <Plus size={16} />
                    创建凭据
                  </button>
                )
              }
            />
          ) : (
            <div className="table-scroll">
              <table>
                <thead>
                  <tr>
                    <th>凭据名称</th>
                    <th>类型</th>
                    <th>状态</th>
                    <th>创建时间</th>
                    <th />
                  </tr>
                </thead>
                <tbody>
                  {resource.data.map((item) => (
                    <tr key={item.id}>
                      <td>
                        <div className="table-name">
                          <span className="resource-avatar">
                            <KeyRound size={18} />
                          </span>
                          <strong>{item.name}</strong>
                        </div>
                      </td>
                      <td>{credentialLabels[item.type] ?? item.type}</td>
                      <td>
                        <Status value={item.status} />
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
                  {managing.type === 'SSH_KEY' ? (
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
                {managing.type === 'SSH_KEY' && (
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
