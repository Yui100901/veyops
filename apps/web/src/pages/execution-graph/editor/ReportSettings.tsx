import { Field } from '../../../components';
import type { StepReport } from '../execution-graph-definition';

const formats = [
  ['JUNIT', 'JUnit 测试报告', 'reports/junit.xml'],
  ['COBERTURA', 'Cobertura 行覆盖率', 'reports/coverage.xml'],
] as const;

export function ReportSettings({
  reports = [],
  onChange,
  canEdit,
  directory,
}: {
  reports?: StepReport[];
  onChange: (value?: StepReport[]) => void;
  canEdit: boolean;
  directory?: string;
}) {
  return (
    <fieldset className="graph-field-card" disabled={!canEdit} data-graph-node-field="reports">
      <legend>测试与覆盖率</legend>
      {formats.map(([format, title, name]) => {
        const report = reports.find((r) => r.format === format);
        const path =
          (directory && directory !== '.' ? directory.replace(/\/$/, '') + '/' : '') + name;
        const update = (next?: StepReport) => {
          const values = reports.filter((r) => r.format !== format);
          if (next) values.push(next);
          onChange(values.length ? values : undefined);
        };
        return (
          <div className="graph-fields" key={format}>
            <label className="checkbox-row">
              <input
                type="checkbox"
                checked={!!report}
                onChange={(e) => update(e.target.checked ? { format, path } : undefined)}
              />
              {title}
            </label>
            {report && (
              <>
                <Field label={title + '路径'}>
                  <input
                    required
                    maxLength={300}
                    placeholder={path}
                    value={report.path}
                    onChange={(e) => update({ ...report, path: e.target.value })}
                  />
                </Field>
                <label className="checkbox-row">
                  <input
                    type="checkbox"
                    checked={!!report.required}
                    onChange={(e) => update({ ...report, required: e.target.checked })}
                  />
                  必须收集{title}，缺失或无效时此步骤失败
                </label>
              </>
            )}
          </div>
        );
      })}
      {!!reports.length && (
        <p className="field-note">
          填写相对本次工作区根目录的 .xml 路径，每份最多 1 MiB。执行机需有 Python
          3。每次命令须重新生成报告，测试是否通过由命令退出码决定。
        </p>
      )}
    </fieldset>
  );
}
