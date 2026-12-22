import { useState } from 'react';
import { api, message, useResource } from '../../api';
import { ErrorBanner, Form, Loading, Modal } from '../../components';
import type { ManagedUser } from '../../models';
import { userRoleNames } from '../../models';
import type { ReleaseEnvironment } from './resource-access';

export interface Protection {
  environmentId: string;
  approverIds: string[];
  blockedServerIds?: string[];
  revision: string;
}

export function ProtectionDialog({
  env,
  projectName,
  initial,
  onClose,
  onSaved,
}: {
  env: ReleaseEnvironment;
  projectName: string;
  initial?: Protection;
  onClose: () => void;
  onSaved: () => void;
}) {
  const users = useResource<ManagedUser[]>('/users');
  const [enabled, setEnabled] = useState(true);
  const [confirmed, setConfirmed] = useState(false);
  const [approvers, setApprovers] = useState(initial?.approverIds ?? []);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  const candidates =
    users.data?.filter(
      (account) =>
        account.status === 'ACTIVE' && account.role !== 'VIEWER' && !account.mustChangePassword,
    ) ?? [];
  const selected = approvers.filter((id) => candidates.some((account) => account.id === id));
  const unchanged =
    initial?.approverIds.length === selected.length &&
    selected.every((id) => initial.approverIds.includes(id));
  const invalid = enabled ? selected.length === 0 || selected.length > 20 || unchanged : !confirmed;
  async function save() {
    if (busy || invalid) return;
    setBusy(true);
    setError('');
    try {
      await api(`/access/environments/${env.id}/protection`, {
        method: 'PUT',
        body: JSON.stringify({
          enabled,
          revision: initial?.revision ?? '',
          environmentRevision: env.revision,
          approverIds: enabled ? selected : [],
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
    <Modal
      busy={busy}
      title="发布保护"
      description={`${projectName} / ${env.name}`}
      onClose={onClose}
    >
      <Form
        onSubmit={(e) => {
          e.preventDefault();
          void save();
        }}
        onCancel={onClose}
        busy={busy}
        error={error}
        submitDisabled={invalid}
        submit={!enabled ? '解除保护' : initial ? '更新审批人' : '启用保护'}
      >
        <p>
          启用后，须由另一名指定成员审批，再由申请人确认执行。此环境的入口和服务器将禁止直接发布。服务器上的临时命令、运维方案和相关定时任务也会被拦截。请先核对并排空已有任务。
        </p>
        {initial && (
          <>
            <small>
              更新审批人或解除保护将使待审批、待执行的申请失效。编辑或删除环境前请先解除保护。
            </small>
            <label className="checkbox-row">
              <input
                type="checkbox"
                checked={enabled}
                onChange={(event) => {
                  setEnabled(event.target.checked);
                  setConfirmed(false);
                }}
                disabled={busy}
              />
              启用发布保护
            </label>
          </>
        )}
        {enabled ? (
          <>
            <ErrorBanner error={users.error} retry={users.reload} />
            {!!initial?.blockedServerIds?.length && (
              <p role="alert" className="field-note">
                当前有 {initial.blockedServerIds.length}{' '}
                台目标无人可审。请指派已启用且有目标查看权限的独立审批人，确认账号已完成首次密码修改。
              </p>
            )}
            {users.loading ? (
              <Loading />
            ) : (
              <fieldset className="access-choices">
                <legend>审批人 · 已选 {selected.length} 人</legend>
                <small>
                  选择 1 至 20
                  名启用的管理员或操作员。受限操作员需能查看此环境和发布目标。审批资格不会授予运行权限。
                </small>
                <div>
                  {candidates.map((account) => (
                    <div className="access-grant-row" key={account.id}>
                      <label>
                        <input
                          type="checkbox"
                          checked={selected.includes(account.id)}
                          disabled={
                            busy || (!selected.includes(account.id) && selected.length >= 20)
                          }
                          onChange={(event) =>
                            setApprovers(
                              event.target.checked
                                ? [...selected, account.id]
                                : selected.filter((id) => id !== account.id),
                            )
                          }
                        />
                        {account.username}
                      </label>
                      <small>
                        {userRoleNames[account.role]} ·{' '}
                        {account.restricted ? '指定范围' : '全局范围'}
                      </small>
                    </div>
                  ))}
                </div>
              </fieldset>
            )}
            {!users.loading && approvers.length > selected.length && (
              <p>部分原审批人已停用、角色已变化或需要修改密码，保存时会移除这些账号。</p>
            )}
            {selected.length === 1 && (
              <small>若唯一的审批人也要申请发布，请再指定一人，申请人不能自批。</small>
            )}
          </>
        ) : (
          <label className="checkbox-row">
            <input
              required
              type="checkbox"
              disabled={busy}
              checked={confirmed}
              onChange={(event) => setConfirmed(event.target.checked)}
            />
            我确认解除此环境的发布保护，允许后续运行无需此项审批。
          </label>
        )}
      </Form>
    </Modal>
  );
}
