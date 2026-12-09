import { useState, type FormEvent } from 'react';
import { message, post } from '../../api';
import { ErrorBanner, Field } from '../../components';
import type { Server, ServerGroup } from '../../models';
import { GroupedTargetPicker } from '../operations/CompactTargetPicker';
import { ConfigFilePreview } from './ConfigFilePreview';
import {
  configFilesPath,
  validations,
  type FilePreview,
  type FileValidation,
} from './config-file-types';

export function ConfigFileWorkspace({
  servers,
  groups,
  initialGroupId,
}: {
  servers: Server[];
  groups: ServerGroup[];
  initialGroupId?: string;
}) {
  const [scope, setScope] = useState<'group' | 'servers'>();
  const [chosenGroup, setGroup] = useState(initialGroupId);
  const [serverIds, setServers] = useState<string[]>([]);
  const [source, setSource] = useState<'server' | 'file'>('server');
  const [reference, setReference] = useState('');
  const [file, setFile] = useState<File>();
  const [path, setPath] = useState('');
  const [sensitive, setSensitive] = useState(true);
  const [validation, setValidation] = useState<FileValidation>('NONE');
  const [report, setReport] = useState<FilePreview>();
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  const mode = scope ?? (groups.length || initialGroupId ? 'group' : 'servers');
  const groupId = chosenGroup ?? (groups.length === 1 ? groups[0].id : '');
  const ids =
    mode === 'group' ? (groups.find((g) => g.id === groupId)?.serverIds ?? []) : serverIds;
  const candidates = servers.filter((s) => ids.includes(s.id));
  const sourceId = candidates.find((s) => s.id === reference)?.id ?? candidates[0]?.id;
  async function preview(event: FormEvent) {
    event.preventDefault();
    if (busy) return;
    setBusy(true);
    setError('');
    try {
      let content: string | undefined;
      if (source === 'file') {
        if (!file || file.size > 256 * 1024)
          throw new Error('请选择 256 KiB 以内的 UTF-8 文本文件。');
        try {
          content = new TextDecoder('utf-8', { fatal: true, ignoreBOM: true }).decode(
            await file.arrayBuffer(),
          );
        } catch {
          throw new Error('参考文件需要使用 UTF-8 编码。');
        }
        if (content.includes('\u0000')) throw new Error('参考文件包含二进制内容。');
      }
      const result = await post<FilePreview>(configFilesPath + '/previews', {
        path,
        sensitive,
        validation,
        ...(mode === 'group' ? { groupId } : { serverIds }),
        ...(source === 'file' ? { content } : { referenceServerId: sourceId }),
      });
      setReport(result);
    } catch (cause) {
      setError(message(cause));
    } finally {
      setBusy(false);
    }
  }
  return (
    <>
      <div hidden={Boolean(report)}>
        <form aria-label="配置文件对比条件" className="inspection-section" onSubmit={preview}>
          <fieldset className="file-config-fields" disabled={busy}>
            <div className="form-grid">
              <Field label="对比范围">
                <select
                  aria-label="对比范围"
                  value={mode}
                  onChange={(e) => setScope(e.target.value as typeof mode)}
                >
                  <option value="group">整组服务器</option>
                  <option value="servers">自选服务器</option>
                </select>
              </Field>
              {mode === 'group' ? (
                <Field label="服务器分组">
                  <select
                    aria-label="服务器分组"
                    value={groupId}
                    onChange={(e) => setGroup(e.target.value)}
                  >
                    <option value="">选择分组</option>
                    {groups.map((g) => (
                      <option key={g.id} value={g.id}>
                        {g.name}（{g.serverIds.length} 台）
                      </option>
                    ))}
                  </select>
                </Field>
              ) : (
                <div className="field">
                  <span>对比服务器</span>
                  <GroupedTargetPicker
                    servers={servers}
                    groups={groups}
                    selection={{ serverIds }}
                    onChange={(selection) => setServers(selection.serverIds ?? [])}
                    fixedServers
                    maxServers={100}
                    showCreateActions={false}
                    label="选择文件对比服务器"
                    disabled={busy}
                  />
                </div>
              )}
              <Field label="目标文件路径" hint="所有目标使用同一个绝对路径。">
                <input
                  required
                  value={path}
                  onChange={(e) => setPath(e.target.value)}
                  placeholder="/etc/nginx/nginx.conf"
                  autoComplete="off"
                />
              </Field>
              <Field label="参考来源">
                <select
                  aria-label="参考来源"
                  value={source}
                  onChange={(e) => {
                    setSource(e.target.value as typeof source);
                    setFile(undefined);
                  }}
                >
                  <option value="server">参考机上的同路径文件</option>
                  <option value="file">本地参考文件</option>
                </select>
              </Field>
              {source === 'server' ? (
                <Field label="参考机">
                  <select
                    aria-label="参考机"
                    value={sourceId ?? ''}
                    onChange={(e) => setReference(e.target.value)}
                  >
                    {!sourceId && <option value="">请先选择目标</option>}
                    {candidates.map((s) => (
                      <option key={s.id} value={s.id}>
                        {s.name}
                      </option>
                    ))}
                  </select>
                </Field>
              ) : (
                <Field label="本地参考文件" hint="UTF-8 文本，最多 256 KiB。">
                  <input
                    aria-label="本地参考文件"
                    type="file"
                    required
                    onChange={(e) => setFile(e.target.files?.[0])}
                  />
                </Field>
              )}
              <Field label="替换前校验">
                <select
                  value={validation}
                  onChange={(e) => setValidation(e.target.value as FileValidation)}
                >
                  {Object.entries(validations).map(([key, label]) => (
                    <option key={key} value={key}>
                      {label}
                    </option>
                  ))}
                </select>
              </Field>
            </div>
            <label className="checkbox-row">
              <input
                type="checkbox"
                checked={sensitive}
                onChange={(e) => setSensitive(e.target.checked)}
              />
              敏感文件，仅显示摘要
            </label>
          </fieldset>
          <ErrorBanner error={error} />
          {ids.length > 100 && <p className="field-note">单次最多比较 100 台，请缩小目标范围。</p>}
          <div className="monitor-toolbar">
            <button
              className="button primary"
              disabled={
                busy ||
                !path.startsWith('/') ||
                !ids.length ||
                ids.length > 100 ||
                (source === 'server' ? !sourceId : !file)
              }
            >
              {busy ? '正在读取目标文件…' : '预览文件差异'}
            </button>
          </div>
        </form>
      </div>
      {report && (
        <ConfigFilePreview key={report.id} report={report} onBack={() => setReport(undefined)} />
      )}
    </>
  );
}
