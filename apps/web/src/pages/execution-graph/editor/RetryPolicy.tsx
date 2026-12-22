import { Field } from '../../../components';
import type { StepRetry } from '../execution-graph-definition';

export function RetryPolicy({
  retry,
  onChange,
  canEdit,
}: {
  retry?: StepRetry;
  onChange: (value?: StepRetry) => void;
  canEdit: boolean;
}) {
  return (
    <fieldset className="graph-field-card" disabled={!canEdit} data-graph-node-field="retry">
      <legend>失败后重试</legend>
      <label className="checkbox-row">
        <input
          type="checkbox"
          checked={!!retry}
          onChange={(e) =>
            onChange(
              e.target.checked
                ? { safeToRepeat: true, count: 1, backoffSeconds: 5, exitCodes: [75] }
                : undefined,
            )
          }
        />
        我已确认此命令无外部副作用，可安全重复执行
      </label>
      {retry && (
        <>
          <p className="field-note">
            仅重试检查或构建命令，沿用本次工作区。安装依赖、发布、超时和未收到退出码的命令不会重放。
          </p>
          <div className="form-grid">
            <Field label="最多重试次数">
              <input
                type="number"
                required
                min={1}
                max={3}
                value={retry.count}
                onChange={(e) => onChange({ ...retry, count: Number(e.target.value) })}
              />
            </Field>
            <Field label="首次退避（秒）" hint="之后逐次加倍，受整链时限约束。">
              <input
                type="number"
                required
                min={1}
                max={60}
                value={retry.backoffSeconds}
                onChange={(e) => onChange({ ...retry, backoffSeconds: Number(e.target.value) })}
              />
            </Field>
          </div>
          <Field
            label="可重试退出码"
            hint="1 至 124，最多 8 个，逗号分隔。请按命令实际返回值填写。"
          >
            <input
              required
              maxLength={40}
              defaultValue={retry.exitCodes.join(',')}
              onChange={(e) =>
                onChange({
                  ...retry,
                  exitCodes: e.target.value.split(/[,，]/).map((code) => Number(code.trim())),
                })
              }
            />
          </Field>
        </>
      )}
    </fieldset>
  );
}
