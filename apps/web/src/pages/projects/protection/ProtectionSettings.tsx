import { useState, type FormEvent } from 'react';
import { api, message } from '../../../api';
import { ErrorBanner, Field, Form, Modal } from '../../../components';
import { submittedForm, trimmedFormValue } from '../../../form-data';
import type { Server } from '../../../models';
import { timeZoneOptions } from '../../../time-zone-options';
import {
  CredentialSelectField,
  useCredentialChoices,
} from '../../infrastructure/CredentialCreateForm';
import type { DatabaseEndpoint, ProtectionConfig } from './protection-model';

function blankEndpoint(database = ''): DatabaseEndpoint {
  return { database, serverId: '', credentialId: '', port: 5432 };
}

function ServerSelect({
  servers,
  label,
  value,
  onChange,
  exclude,
}: {
  servers: Server[];
  label: string;
  value: string;
  onChange: (id: string) => void;
  exclude?: string;
}) {
  return (
    <Field label={label} required>
      <select required value={value} onChange={(e) => onChange(e.target.value)}>
        <option value="">选择服务器</option>
        {value && !servers.some((s) => s.id === value) && (
          <option value={value} disabled>
            原服务器不可用
          </option>
        )}
        {servers.map((s) => (
          <option key={s.id} value={s.id} disabled={s.id === exclude}>
            {s.name}
          </option>
        ))}
      </select>
    </Field>
  );
}

export function ProtectionSettings({
  base,
  initial,
  servers,
  onClose,
  onSaved,
}: {
  base: string;
  initial: ProtectionConfig | null;
  servers: Server[];
  onClose: () => void;
  onSaved: () => void;
}) {
  const credentials = useCredentialChoices();
  const options =
    credentials.data?.filter((c) => c.type === 'USERNAME_PASSWORD' && c.status === 'ACTIVE') ?? [];
  const [source, setSource] = useState(initial?.source ?? blankEndpoint());
  const [store, setStore] = useState(initial?.storage.serverId ?? '');
  const [withValidation, setWithValidation] = useState(!!initial?.validation);
  const [validation, setValidation] = useState(initial?.validation ?? blankEndpoint('postgres'));
  const [withCheck, setWithCheck] = useState(!!initial?.check);
  const [schedule, setSchedule] = useState(!!initial?.cron);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');

  function endpoint(checking: boolean) {
    const value = checking ? validation : source;
    const change = checking ? setValidation : setSource;
    const prefix = checking ? '验证' : '源库';
    return (
      <div className="protection-fields">
        <ServerSelect
          label={prefix + '服务器'}
          servers={servers}
          value={value.serverId}
          exclude={checking ? source.serverId : undefined}
          onChange={(serverId) => change({ ...value, serverId })}
        />
        <Field label={checking ? '管理连接库' : '数据库名'} required>
          <input
            required
            maxLength={63}
            value={value.database}
            onChange={(e) => change({ ...value, database: e.target.value })}
          />
        </Field>
        <Field label={prefix + '端口'} required>
          <input
            required
            type="number"
            min={1}
            max={65535}
            value={value.port || ''}
            onChange={(e) => change({ ...value, port: Number(e.target.value) })}
          />
        </Field>
        <CredentialSelectField
          label={prefix + '数据库凭据'}
          required
          value={value.credentialId ?? ''}
          types={['USERNAME_PASSWORD']}
          onCreated={(entry) => {
            credentials.includeCreated(entry);
            change({ ...value, credentialId: entry.id });
          }}
          onChange={(e) => change({ ...value, credentialId: e.target.value })}
        >
          <option value="">选择账号密码凭据</option>
          {value.credentialId && !options.some((c) => c.id === value.credentialId) && (
            <option value={value.credentialId ?? ''} disabled>
              原凭据不可用
            </option>
          )}
          {options.map((c) => (
            <option key={c.id} value={c.id}>
              {c.name}
            </option>
          ))}
        </CredentialSelectField>
      </div>
    );
  }

  async function submit(event: FormEvent<HTMLFormElement>) {
    const form = submittedForm(event);
    if (busy) return;
    setError('');
    if (source.serverId === store || (withValidation && validation.serverId === source.serverId)) {
      setError('请选择与源库不同的存放服务器和验证服务器。');
      return;
    }
    const column = trimmedFormValue(form, 'column');
    const marker = String(form.get('marker') ?? '');
    if (withValidation && withCheck && !column && marker) {
      setError('填写标记值时需要指定标记列。');
      return;
    }
    const check =
      withValidation && withCheck
        ? {
            schema: trimmedFormValue(form, 'schema'),
            table: trimmedFormValue(form, 'table'),
            ...(column ? { column, value: marker } : {}),
          }
        : null;
    setBusy(true);
    try {
      await api(base, {
        method: 'PUT',
        body: JSON.stringify({
          source: { ...source, database: source.database.trim() },
          storage: { serverId: store, directory: trimmedFormValue(form, 'directory') },
          validation: withValidation
            ? { ...validation, database: validation.database.trim() }
            : null,
          check,
          cron: schedule ? trimmedFormValue(form, 'cron') : null,
          timeZone:
            trimmedFormValue(form, 'timeZone') ||
            initial?.timeZone ||
            Intl.DateTimeFormat().resolvedOptions().timeZone ||
            'UTC',
          retentionDays: Number(form.get('retentionDays')),
          expectedRevision: initial?.revision ?? 0,
        }),
      });
      onSaved();
    } catch (err) {
      setError(message(err));
    } finally {
      setBusy(false);
    }
  }

  return (
    <Modal title="PostgreSQL 保护设置" wide busy={busy} onClose={onClose}>
      <Form
        onSubmit={submit}
        onCancel={onClose}
        busy={busy}
        submitDisabled={!credentials.data || servers.length < 2}
        error={error}
        submit="保存设置"
      >
        <ErrorBanner error={credentials.error} retry={credentials.reload} />
        {servers.length < 2 && <p className="field-note">异机备份需要至少两台已登记的服务器。</p>}
        <fieldset className="protection-group">
          <legend>源数据库</legend>
          <p className="field-note">
            通过 SSH 连接源服务器。数据库账号需要读取业务数据和 PostgreSQL 集群标识。
          </p>
          {endpoint(false)}
        </fieldset>
        <fieldset className="protection-group">
          <legend>异机存放</legend>
          <div className="protection-fields">
            <ServerSelect
              label="存放服务器"
              servers={servers}
              value={store}
              onChange={setStore}
              exclude={source.serverId}
            />
            <Field label="存放目录" required hint="使用已创建、允许 SSH 账号写入的绝对目录。">
              <input
                name="directory"
                required
                placeholder="/srv/backups/postgres"
                defaultValue={initial?.storage.directory}
              />
            </Field>
            <Field label="保留天数" required>
              <input
                name="retentionDays"
                type="number"
                required
                min={1}
                max={3650}
                defaultValue={initial?.retentionDays ?? 30}
              />
            </Field>
          </div>
        </fieldset>
        <fieldset className="protection-group">
          <legend>执行计划</legend>
          <label className="protection-toggle">
            <input
              type="checkbox"
              checked={schedule}
              onChange={(e) => setSchedule(e.target.checked)}
            />
            启用定时备份
          </label>
          {schedule && (
            <div className="protection-fields">
              <p className="field-note protection-fields-note">
                源服务器和存放服务器均需开启自动执行授权。
              </p>
              <Field label="五段 Cron" required>
                <input name="cron" required defaultValue={initial?.cron ?? '0 2 * * *'} />
              </Field>
              <Field label="计划时区" required>
                <input
                  name="timeZone"
                  list="protection-time-zones"
                  required
                  defaultValue={
                    initial?.timeZone ?? (Intl.DateTimeFormat().resolvedOptions().timeZone || 'UTC')
                  }
                />
              </Field>
              <datalist id="protection-time-zones">
                {timeZoneOptions.map((zone) => (
                  <option key={zone.value} value={zone.value} />
                ))}
              </datalist>
            </div>
          )}
        </fieldset>
        <fieldset className="protection-group">
          <legend>隔离恢复演练</legend>
          <label className="protection-toggle">
            <input
              type="checkbox"
              checked={withValidation}
              onChange={(e) => setWithValidation(e.target.checked)}
            />
            配置验证环境
          </label>
          {withValidation && (
            <>
              <p className="field-note">
                选择独立的 PostgreSQL
                集群。验证账号需能创建临时空库并读取集群标识；演练结束后平台清理临时库。
              </p>
              {endpoint(true)}
              <label className="protection-toggle">
                <input
                  type="checkbox"
                  checked={withCheck}
                  onChange={(e) => setWithCheck(e.target.checked)}
                />
                核对业务表或标记
              </label>
              {withCheck && (
                <div className="protection-fields">
                  <Field label="模式" required>
                    <input
                      name="schema"
                      required
                      defaultValue={initial?.check?.schema ?? 'public'}
                    />
                  </Field>
                  <Field label="业务表" required>
                    <input name="table" required defaultValue={initial?.check?.table} />
                  </Field>
                  <Field label="标记列">
                    <input name="column" defaultValue={initial?.check?.column} />
                  </Field>
                  <Field label="预期标记值" hint="使用非敏感的测试标记。">
                    <input name="marker" defaultValue={initial?.check?.value} />
                  </Field>
                </div>
              )}
            </>
          )}
        </fieldset>
      </Form>
    </Modal>
  );
}
