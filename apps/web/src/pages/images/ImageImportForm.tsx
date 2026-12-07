import { useEffect, useRef, useState, type FormEvent } from 'react';
import { api, message, post } from '../../api';
import { ErrorBanner, Field } from '../../components';
import { ImageArchivePreview } from './ImageArchivePreview';
import type { ImageArchive, SubmittedImageTask } from './image-types';

type Preview = ImageArchive & {
  uploadId: string;
  targetPlatform: string;
  canImport: boolean;
  issues: string[];
};

export function ImageImportForm({
  serverId,
  serverName,
  onDone,
  onClose,
}: {
  serverId: string;
  serverName: string;
  onDone: (tasks: SubmittedImageTask[]) => void;
  onClose: () => void;
}) {
  const base = '/images/servers/' + encodeURIComponent(serverId) + '/imports';
  const [file, setFile] = useState<File>();
  const [preview, setPreview] = useState<Preview>();
  const [error, setError] = useState('');
  const [phase, setPhase] = useState<'preview' | 'confirm'>();
  const upload = useRef<AbortController | null>(null);
  const confirming = useRef(false);
  useEffect(() => () => upload.current?.abort(), []);

  async function inspect() {
    if (!file || upload.current || confirming.current) return;
    const controller = new AbortController();
    upload.current = controller;
    setPhase('preview');
    setPreview(undefined);
    setError('');
    try {
      const result = await api<Preview>(base + '/preview', {
        method: 'POST',
        headers: { 'Content-Type': 'application/octet-stream' },
        body: file,
        signal: controller.signal,
      });
      if (!controller.signal.aborted) setPreview(result);
    } catch (err) {
      if (!controller.signal.aborted) setError(message(err));
    } finally {
      upload.current = null;
      if (!controller.signal.aborted) setPhase(undefined);
    }
  }

  async function submit(event: FormEvent) {
    event.preventDefault();
    if (!preview) return inspect();
    if (!preview.canImport || phase || confirming.current) return;
    confirming.current = true;
    setPhase('confirm');
    setError('');
    try {
      const result = await post<{ tasks: SubmittedImageTask[] }>(
        base + '/' + encodeURIComponent(preview.uploadId) + '/confirm',
      );
      onDone(result.tasks);
    } catch (err) {
      setError(message(err));
    } finally {
      confirming.current = false;
      setPhase(undefined);
    }
  }

  return (
    <form className="image-operation" aria-label="导入镜像归档" onSubmit={submit}>
      <h3>导入镜像归档</h3>
      <fieldset>
        <p className="field-note">
          目标服务器 · <strong>{serverName}</strong>
          {preview?.targetPlatform && ' · ' + preview.targetPlatform}
        </p>
        <Field label="镜像归档" hint="支持 docker save 或平台导出的 .tar、.tar.gz 文件，最大 2 GiB。">
          <input
            type="file"
            required
            accept=".tar,.tar.gz,.tgz"
            disabled={!!phase}
            onChange={(event) => {
              setFile(event.target.files?.[0]);
              setPreview(undefined);
              setError('');
            }}
          />
        </Field>
        {preview && <ImageArchivePreview archive={preview} />}
        {preview?.issues.map((issue) => (
          <ErrorBanner key={issue} error={issue} />
        ))}
        <ErrorBanner error={error} />
        <div className="workbench-actions">
          {preview && (
            <button
              type="button"
              className="button secondary"
              disabled={!!phase}
              onClick={() => void inspect()}
            >
              重新校验
            </button>
          )}
          <button
            type="submit"
            className="button primary"
            disabled={!file || !!phase || (preview && !preview.canImport)}
          >
            {phase === 'preview'
              ? '正在上传并校验…'
              : phase === 'confirm'
                ? '正在提交…'
                : preview
                  ? '确认导入'
                  : '预览并校验'}
          </button>
          <button
            type="button"
            className="button secondary"
            disabled={phase === 'confirm'}
            onClick={onClose}
          >
            取消
          </button>
        </div>
      </fieldset>
    </form>
  );
}
