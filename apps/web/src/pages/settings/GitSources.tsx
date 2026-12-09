import { useState, type FormEvent } from 'react';
import { api, formatTime, message, post, useResource } from '../../api';
import { ErrorBanner, Field, Form, PageHeader, Section } from '../../components';
import { InlineEditor } from '../../InlineEditor';
import type { User } from '../../models';
import { sourceStates, type GitSource } from '../projects/repositories/GitSourcePicker';

export default function GitSourcesPage({ user }: { user: User }) {
  return user.role === 'ADMIN' ? (
    <Management />
  ) : (
    <PageHeader title="Git 来源" description="仅管理员可管理 Git 来源。" />
  );
}
function Management() {
  const list = useResource<GitSource[]>('/git-sources');
  const [edit, setEdit] = useState<GitSource | 'new'>(),
    [busy, setBusy] = useState(''),
    [error, setError] = useState('');
  async function refresh(id: string) {
    setBusy(id);
    setError('');
    try {
      await post('/git-sources/' + id + '/refresh', {});
    } catch (e) {
      setError(message(e));
    } finally {
      await list.reload();
      setBusy('');
    }
  }
  return (
    <>
      <PageHeader
        title="Git 来源"
        description="从托管平台读取仓库摘要，供项目和执行链选用。"
        action={
          <a href="#/settings" className="button secondary">
            系统设置
          </a>
        }
      />
      <ErrorBanner error={error || list.error} retry={list.reload} />
      {edit ? (
        <SourceEditor
          source={edit === 'new' ? undefined : edit}
          close={() => setEdit(undefined)}
          saved={async (id, first) => {
            setEdit(undefined);
            await list.reload();
            if (first) await refresh(id);
          }}
        />
      ) : (
        <Section
          title="仓库来源"
          action={
            <button type="button" disabled={!!busy} onClick={() => setEdit('new')}>
              添加 Git 来源
            </button>
          }
        >
          {list.data?.length === 0 && (
            <p>可添加自建 Gitea、GitLab 或 GitHub 实例。其他 Git 服务可在项目中手动填写地址。</p>
          )}
          {list.data?.map((s) => (
            <div className="setting-row" key={s.id}>
              <div>
                <strong>{s.name}</strong>
                <p>
                  {s.provider} · {s.instance} ·{' '}
                  {s.account ? '指定账号 ' + s.account : '当前认证账号'} ·{' '}
                  {busy === s.id ? '同步中' : sourceStates[s.state]}
                </p>
                <small>
                  {s.lastSuccess ? '上次成功 ' + formatTime(s.lastSuccess) : '尚无成功同步'}
                </small>
              </div>
              <div className="workbench-actions">
                <button
                  type="button"
                  className="button secondary small"
                  disabled={!!busy || !s.enabled}
                  onClick={() => refresh(s.id)}
                >
                  刷新摘要
                </button>
                <button
                  type="button"
                  className="button secondary small"
                  disabled={!!busy}
                  onClick={() => setEdit(s)}
                >
                  编辑
                </button>
              </div>
            </div>
          ))}
        </Section>
      )}
    </>
  );
}
function SourceEditor({
  source,
  close,
  saved,
}: {
  source?: GitSource;
  close: () => void;
  saved: (id: string, first: boolean) => Promise<void>;
}) {
  const [provider, setProvider] = useState<GitSource['provider']>(source?.provider ?? 'GITEA'),
    [instance, setInstance] = useState(source?.instance ?? '');
  const [busy, setBusy] = useState(false),
    [error, setError] = useState('');
  const [credentialId, setCredentialId] = useState(source?.credentialId ?? '');
  const credentials =
    useResource<{ id: string; name: string; type: string; status: string }[]>('/credentials');
  async function submit(e: FormEvent<HTMLFormElement>) {
    e.preventDefault();
    const form = new FormData(e.currentTarget),
      str = (name: string) => String(form.get(name) ?? '').trim();
    const dto = {
      provider,
      instance,
      name: str('name'),
      account: str('account'),
      credentialId: credentialId || null,
      enabled: form.has('enabled'),
      sharePrivate: form.has('sharePrivate'),
    };
    setBusy(true);
    setError('');
    try {
      const result = source
        ? await api<{ id: string }>('/git-sources/' + source.id, {
            method: 'PATCH',
            body: JSON.stringify(dto),
          })
        : await post<{ id: string }>('/git-sources', dto);
      await saved(result.id, !source && dto.enabled);
    } catch (err) {
      setError(message(err));
    } finally {
      setBusy(false);
    }
  }
  return (
    <InlineEditor title={source ? '编辑 Git 来源' : '添加 Git 来源'} onClose={close} busy={busy}>
      <Form onSubmit={submit} busy={busy} error={error || credentials.error} onCancel={close}>
        <Field label="来源名称" required>
          <input name="name" required maxLength={100} defaultValue={source?.name} />
        </Field>
        <Field label="托管平台">
          <select
            disabled={!!source}
            value={provider}
            onChange={(e) => {
              const next = e.target.value as GitSource['provider'];
              setProvider(next);
              if (next === 'GITHUB' && !instance) setInstance('https://github.com');
            }}
          >
            <option value="GITEA">Gitea</option>
            <option value="GITLAB">GitLab</option>
            <option value="GITHUB">GitHub</option>
          </select>
        </Field>
        <Field label="实例地址" required hint="填写网站地址，可包含自建实例的子路径。">
          <input
            required
            type="url"
            disabled={!!source}
            value={instance}
            placeholder="https://git.example.com"
            onChange={(e) => setInstance(e.target.value)}
          />
        </Field>
        <Field label="指定用户名" hint="留空时列出当前认证账号可访问的仓库，需要绑定 API 凭据。">
          <input name="account" defaultValue={source?.account} maxLength={255} />
        </Field>
        <Field
          label="只读 API 凭据"
          hint="请选择具有仓库列表读取权限的 Git Token。项目单独配置检出凭据。"
        >
          <select
            name="credentialId"
            value={credentialId}
            onChange={(e) => setCredentialId(e.target.value)}
          >
            <option value="">匿名列出指定账号的公开仓库</option>
            {credentialId && !credentials.data?.some((c) => c.id === credentialId) && (
              <option value={credentialId}>保留当前凭据</option>
            )}
            {credentials.data
              ?.filter(
                (c) =>
                  c.type === 'GIT_TOKEN' &&
                  (c.status === 'ACTIVE' || c.id === source?.credentialId),
              )
              .map((c) => (
                <option key={c.id} value={c.id}>
                  {c.name}
                </option>
              ))}
          </select>
        </Field>
        <label className="checkbox-row">
          <input type="checkbox" name="sharePrivate" defaultChecked={source?.sharePrivate} />
          允许运维人员浏览并选用此来源的非公开仓库摘要
        </label>
        <label className="checkbox-row">
          <input type="checkbox" name="enabled" defaultChecked={source?.enabled ?? true} />
          启用来源
        </label>
      </Form>
    </InlineEditor>
  );
}
