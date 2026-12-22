import { GitSourcePicker } from './GitSourcePicker';
import { useState, type FormEvent } from 'react';
import { api, message, post } from '../../../api';
import { ErrorBanner, Field, Form, Modal } from '../../../components';
import { InlineEditor } from '../../../InlineEditor';
import type { Repository, User } from '../../../models';
import {
  CredentialSelectField,
  useCredentialChoices,
} from '../../infrastructure/CredentialCreateForm';

export function ProjectRepositoryEditor({
  projectId,
  role,
  repository,
  initialUrl,
  selectForFlow = false,
  onAddedMany,
  modal = false,
  onClose,
  onSaved,
}: {
  projectId: string;
  role: User['role'];
  repository?: Repository;
  initialUrl?: string;
  selectForFlow?: boolean;
  onAddedMany?: () => void | Promise<void>;
  modal?: boolean;
  onClose: () => void;
  onSaved: (repository: Repository) => void | Promise<void>;
}) {
  const [mode, setMode] = useState<'manual' | 'source'>(
    repository || initialUrl ? 'manual' : 'source',
  );
  const canChooseCredential = role === 'ADMIN';
  const credentials = useCredentialChoices(canChooseCredential);
  const [credentialId, setCredentialId] = useState(repository?.credentialId ?? '');
  const [cloneUrl, setCloneUrl] = useState(repository?.cloneUrl ?? initialUrl ?? '');
  const isSSH = /^(git@|ssh:\/\/)/.test(cloneUrl.trim());
  const kinds = isSSH
    ? (['GIT_SSH_KEY'] as const)
    : (['GIT_TOKEN', 'GIT_PASSWORD', 'USERNAME_PASSWORD'] as const);
  const gitCredentials = credentials.data?.filter(
    ({ type, status }) => kinds.some((kind) => kind === type) && status === 'ACTIVE',
  );
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  async function save(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (modal) event.stopPropagation();
    if (busy) return;
    const form = new FormData(event.currentTarget);
    const text = (key: string) => String(form.get(key) ?? '').trim();
    const payload = {
      name: text('name'),
      description: text('description'),
      cloneUrl: text('cloneUrl'),
      provider: text('provider'),
      ...(canChooseCredential && { credentialId: text('credentialId') || null }),
    };
    setBusy(true);
    setError('');
    const path = `/projects/${projectId}/repositories`;
    try {
      const saved = repository
        ? await api<Repository>(`${path}/${repository.id}`, {
            method: 'PATCH',
            body: JSON.stringify(payload),
          })
        : await post<Repository>(path, payload);
      await onSaved(saved);
    } catch (cause) {
      setError(message(cause));
    } finally {
      setBusy(false);
    }
  }
  const Editor = modal ? Modal : InlineEditor;
  const close = () => {
    if (!busy) onClose();
  };
  return (
    <Editor title={repository ? '编辑仓库' : '添加仓库'} onClose={close} {...(!modal && { busy })}>
      {!repository && (
        <div className="workbench-actions" aria-label="添加仓库方式">
          <button
            type="button"
            className="button secondary"
            aria-pressed={mode === 'source'}
            disabled={busy}
            onClick={() => setMode('source')}
          >
            从 Git 来源选择
          </button>
          <button
            type="button"
            className="button secondary"
            aria-pressed={mode === 'manual'}
            disabled={busy}
            onClick={() => setMode('manual')}
          >
            手动填写
          </button>
        </div>
      )}
      {mode === 'source' ? (
        <GitSourcePicker
          projectId={projectId}
          role={role}
          single={selectForFlow || modal}
          busy={busy}
          setBusy={setBusy}
          onClose={close}
          onSaved={async (rows) => {
            if (rows.length > 1 && onAddedMany) await onAddedMany();
            else if (rows[0]) await onSaved(rows[0]);
          }}
        />
      ) : (
        <Form
          onSubmit={save}
          error={error}
          busy={busy}
          submit={repository ? '保存' : selectForFlow ? '加入项目并选用' : '添加仓库'}
          onCancel={close}
        >
          <Field label="名称" required>
            <input name="name" required autoFocus defaultValue={repository?.name} maxLength={100} />
          </Field>
          <Field
            label="Git 仓库地址"
            required
            hint="支持 HTTP(S)、git@主机:组织/仓库.git 或 ssh://git@主机:端口/组织/仓库.git。"
          >
            <input
              name="cloneUrl"
              placeholder="https://github.com/team/repository.git"
              type="text"
              pattern="(https?://|git@|ssh://git@).+"
              value={cloneUrl}
              onChange={(e) => {
                if (isSSH !== /^(git@|ssh:\/\/)/.test(e.target.value.trim())) setCredentialId('');
                setCloneUrl(e.target.value);
              }}
              required
            />
          </Field>
          {canChooseCredential && (
            <>
              <CredentialSelectField
                label={isSSH ? 'Git SSH 只读部署密钥' : 'Git 认证凭据（可选）'}
                required={isSSH}
                name="credentialId"
                types={kinds}
                value={credentialId}
                disabled={busy}
                onChange={(event) => setCredentialId(event.target.value)}
                onCreated={(item) => {
                  credentials.includeCreated(item);
                  setCredentialId(item.id);
                }}
              >
                <option value="">{isSSH ? '请绑定单仓库部署密钥' : '公开仓库，无需认证'}</option>
                {repository?.credentialId &&
                  cloneUrl === repository.cloneUrl &&
                  !gitCredentials?.some(({ id }) => id === repository.credentialId) && (
                    <option value={repository.credentialId}>保留当前凭据</option>
                  )}
                {gitCredentials?.map(({ id, name }) => (
                  <option key={id} value={id}>
                    {name}
                  </option>
                ))}
              </CredentialSelectField>
              <ErrorBanner error={credentials.error} retry={credentials.reload} />
            </>
          )}
          <Field label="代码托管平台">
            <select name="provider" defaultValue={repository?.provider ?? 'CUSTOM'}>
              <option value="CUSTOM">自建或其他</option>
              <option value="GITHUB">GitHub</option>
              <option value="GITLAB">GitLab</option>
              <option value="GITEA">Gitea</option>
              <option value="BITBUCKET">Bitbucket</option>
            </select>
          </Field>
          <Field label="说明">
            <textarea
              name="description"
              defaultValue={repository?.description}
              maxLength={2000}
              rows={2}
            />
          </Field>
          <p className="field-note">保存后会读取远端默认分支、分支列表和最新提交。</p>
        </Form>
      )}
    </Editor>
  );
}
