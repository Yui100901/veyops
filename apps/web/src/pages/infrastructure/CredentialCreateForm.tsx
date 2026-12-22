import { useId, useRef, useState, type ComponentProps, type FormEvent } from 'react';
import { createPortal } from 'react-dom';
import { Plus } from 'lucide-react';
import { message, post, useResource } from '../../api';
import { Field, Form, Modal } from '../../components';
import { InlineEditor } from '../../InlineEditor';
import { submittedForm, trimmedFormValue } from '../../form-data';
import type { Credential, Server } from '../../models';
import './credential-choice.css';

const labels = {
  SSH_PASSWORD: 'SSH 密码',
  SSH_KEY: 'SSH 私钥',
  GIT_SSH_KEY: 'Git SSH 只读部署密钥',
  GIT_TOKEN: 'Git Token',
  GIT_PASSWORD: 'Git 账号密码',
  API_KEY: 'API Key',
  API_SECRET: 'API Secret',
  DOCKER_REGISTRY: 'Docker Registry 账号密码',
  USERNAME_PASSWORD: '账号密码',
  CUSTOM_SECRET: '共享密钥',
};
type CredentialKind = keyof typeof labels;
export const credentialLabels: Record<string, string> = { ...labels, SSH_PRIVATE_KEY: 'SSH 私钥' };
export const credentialKinds = Object.keys(labels) as CredentialKind[];

export function isAccountCredential(type: string) {
  return ['GIT_PASSWORD', 'DOCKER_REGISTRY', 'USERNAME_PASSWORD'].includes(type);
}

const secretFields: Record<CredentialKind, string> = {
  SSH_PASSWORD: 'password',
  SSH_KEY: 'privateKey',
  GIT_SSH_KEY: 'privateKey',
  GIT_TOKEN: 'token',
  GIT_PASSWORD: 'password',
  API_KEY: 'apiKey',
  API_SECRET: 'secret',
  DOCKER_REGISTRY: 'password',
  USERNAME_PASSWORD: 'password',
  CUSTOM_SECRET: 'value',
};

export function readCredentialSecret(type: string, form: FormData): Record<string, string> {
  if (!Object.hasOwn(secretFields, type)) throw new Error('不支持此凭据类型');
  const secret = { [secretFields[type as CredentialKind]]: String(form.get('secret') ?? '') };
  if (isAccountCredential(type)) {
    secret.username = trimmedFormValue(form, 'username');
    if (!secret.username) throw new Error('保存密码时需要同时提供用户名');
  }
  if (type === 'GIT_SSH_KEY') {
    for (const field of ['sshUrl', 'hostKey', 'hookUrl'])
      secret[field] = trimmedFormValue(form, field);
    secret.serverIds = form.getAll('serverIds').join(',');
    if (!secret.sshUrl || !secret.hostKey || !secret.serverIds)
      throw new Error('请填写仓库地址、主机公钥并选择执行机');
  }
  if (isPrivateKey(type) && form.get('passphrase'))
    secret.passphrase = String(form.get('passphrase'));
  return secret;
}

export const isPrivateKey = (type: string) => type === 'SSH_KEY' || type === 'GIT_SSH_KEY';

export function GitKeyBinding({ replace = false }: { replace?: boolean }) {
  const servers = useResource<Server[]>('/servers');
  const list = servers.data?.filter((s) => s.hostKeyFingerprint);
  return (
    <>
      <p className="field-note">
        {replace
          ? '只改名称或状态时请留空。轮换密钥或调整授权时须重新提供整组配置。'
          : '请在代码托管平台为此仓库单独添加只读 Ed25519 部署密钥。'}
      </p>
      <Field label="Git SSH 克隆地址" required={!replace} hint="必须与项目仓库地址完全相同。">
        <input
          name="sshUrl"
          required={!replace}
          autoComplete="off"
          placeholder="git@git.example.com:team/App.git"
        />
      </Field>
      <Field
        label="Git 主机公钥"
        required={!replace}
        hint="请从可信渠道核对 Ed25519 公钥，不能只填指纹。"
      >
        <input
          name="hostKey"
          autoComplete="off"
          required={!replace}
          placeholder="ssh-ed25519 AAAA…"
          spellCheck={false}
        />
      </Field>
      <Field
        label="允许检出的执行机"
        required={!replace}
        hint={
          servers.error ||
          (list?.length === 0
            ? '请先在服务器页面核对主机指纹。'
            : '可多选。仅授权可信执行机，需支持 OpenSSH 代理转发。')
        }
      >
        <select
          name="serverIds"
          multiple
          required={!replace}
          size={Math.min(5, Math.max(2, list?.length ?? 0))}
        >
          {list?.map((s) => (
            <option value={s.id} key={s.id}>
              {s.name} · {s.host}
            </option>
          ))}
        </select>
      </Field>
      <Field
        label="Gitea Hook 对应地址（可选）"
        hint="使用 Gitea Hook 时填写同一仓库的完整 HTTPS 克隆地址。"
      >
        <input
          name="hookUrl"
          type="url"
          pattern="https://.+"
          placeholder="https://git.example.com/team/App.git"
        />
      </Field>
    </>
  );
}

export function useCredentialChoices(enabled = true) {
  const resource = useResource<Credential[]>(enabled ? '/credentials' : null);
  function includeCreated(item: Credential) {
    resource.setData((list) => [item, ...(list ?? []).filter(({ id }) => id !== item.id)]);
    void resource.reload();
  }
  return { ...resource, includeCreated };
}

type CreateProps = {
  types?: readonly CredentialKind[];
  onCreated: (credential: Credential) => void;
};

export function CredentialCreateForm({
  types = credentialKinds,
  onCreated,
  onClose,
  dialog = false,
}: CreateProps & { onClose: () => void; dialog?: boolean }) {
  const [type, setType] = useState<CredentialKind>(types[0]);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  const submitting = useRef(false);
  const account = isAccountCredential(type);
  async function create(event: FormEvent<HTMLFormElement>) {
    event.stopPropagation();
    const form = submittedForm(event);
    if (submitting.current) return;
    submitting.current = true;
    setBusy(true);
    setError('');
    try {
      const created = await post<Credential>('/credentials', {
        name: trimmedFormValue(form, 'name'),
        type,
        secret: readCredentialSecret(type, form),
      });
      onCreated(created);
      onClose();
    } catch (err) {
      setError(message(err));
    } finally {
      submitting.current = false;
      setBusy(false);
    }
  }
  const Frame = dialog ? Modal : InlineEditor;
  return (
    <Frame title="创建安全凭据" busy={busy} onClose={onClose}>
      <Form onSubmit={create} busy={busy} error={error} submit="加密并保存" onCancel={onClose}>
        <Field label="凭据名称" required>
          <input name="name" required autoFocus placeholder="例如 production SSH" maxLength={100} />
        </Field>
        {types.length > 1 && (
          <Field label="凭据类型" required>
            <select value={type} onChange={(e) => setType(e.target.value as CredentialKind)}>
              {types.map((t) => (
                <option key={t} value={t}>
                  {labels[t]}
                </option>
              ))}
            </select>
          </Field>
        )}
        {account && (
          <Field label="用户名" required>
            <input name="username" required autoComplete="off" />
          </Field>
        )}
        <Field
          label={isPrivateKey(type) ? '私钥内容' : account ? '密码' : labels[type]}
          required
          hint={
            type === 'CUSTOM_SECRET'
              ? '用于 Gitea Webhook 时，请使用至少 32 字节的随机密钥。'
              : undefined
          }
        >
          {isPrivateKey(type) ? (
            <textarea
              key={type}
              name="secret"
              required
              rows={7}
              className="mono"
              placeholder="-----BEGIN OPENSSH PRIVATE KEY-----"
              autoComplete="off"
              spellCheck={false}
            />
          ) : (
            <input key={type} name="secret" type="password" required autoComplete="new-password" />
          )}
        </Field>
        {type === 'GIT_SSH_KEY' && <GitKeyBinding />}
        {isPrivateKey(type) && (
          <Field label="私钥口令（可选）">
            <input name="passphrase" type="password" autoComplete="new-password" />
          </Field>
        )}
      </Form>
    </Frame>
  );
}

export function CreateCredentialButton({
  types,
  onCreated,
  disabled,
}: CreateProps & { disabled?: boolean }) {
  const [open, setOpen] = useState(false);
  return (
    <>
      <button
        className="button secondary small add-action"
        type="button"
        disabled={disabled}
        onClick={() => setOpen(true)}
      >
        <Plus size={14} aria-hidden="true" /> 新建凭据
      </button>
      {open &&
        createPortal(
          <CredentialCreateForm
            types={types}
            onCreated={onCreated}
            onClose={() => setOpen(false)}
            dialog
          />,
          document.body,
        )}
    </>
  );
}

export function CredentialSelectField({
  label,
  hint,
  types,
  onCreated,
  id,
  ...select
}: ComponentProps<'select'> & Partial<CreateProps> & { label: string; hint?: string }) {
  const generatedId = useId();
  const selectId = id ?? generatedId;
  return (
    <div className="field credential-choice">
      <label htmlFor={selectId}>
        {label}
        {select.required && <span className="required"> *</span>}
      </label>
      <div className="credential-choice-controls">
        <select
          {...select}
          id={selectId}
          aria-describedby={hint ? selectId + '-hint' : select['aria-describedby']}
        />
        {onCreated && (
          <CreateCredentialButton types={types} onCreated={onCreated} disabled={select.disabled} />
        )}
      </div>
      {hint && <small id={selectId + '-hint'}>{hint}</small>}
    </div>
  );
}
