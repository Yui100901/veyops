const problems = {
  MISSING: '找不到文件',
  UNSAFE: '路径、链接或文件归属不安全',
  LIMIT: '超过大小或解析上限',
  EMPTY: '报告为空或无可统计数据',
  INVALID: '报告格式无效',
  UNAVAILABLE: '读取失败，请检查 Python 3 和执行时限',
  UNCHANGED: '本次命令没有更新报告',
};
export type ReportRow = {
  nodeId: string;
  serverId: string;
  serverName: string;
  attempt: number;
  format: 'JUNIT' | 'COBERTURA';
  issue?: keyof typeof problems;
  passed: number;
  failed: number;
  skipped: number;
  durationMs: number;
  failedCases?: number[];
  covered: number;
  lines: number;
  previousPercent?: number;
  required: boolean;
};
export function ReportEvidence({
  reports,
  title,
}: {
  reports: ReportRow[];
  title: (id: string) => string;
}) {
  const tests = reports.filter((r) => r.format === 'JUNIT' && !r.issue);
  const total = (field: 'passed' | 'failed' | 'skipped') =>
    tests.reduce((sum, r) => sum + r[field], 0);
  return (
    <section className="graph-field-card" aria-label="测试与覆盖率">
      <strong>测试与覆盖率</strong>
      {!!tests.length && (
        <p>
          通过 {total('passed')} · 失败 {total('failed')} · 跳过 {total('skipped')}
        </p>
      )}
      {reports.map((r) => {
        const pct = r.lines ? (100 * r.covered) / r.lines : 0;
        const delta = r.previousPercent == null ? undefined : pct - r.previousPercent;
        return (
          <div className="graph-fields" key={r.nodeId + '-' + r.serverId + '-' + r.format}>
            <strong>
              {title(r.nodeId)} · {r.serverName || r.serverId} · 第 {r.attempt} 次
            </strong>
            {r.issue ? (
              <p>
                {r.format === 'JUNIT' ? 'JUnit' : 'Cobertura'} · {r.required ? '必需' : '可选'} ·{' '}
                {problems[r.issue]}
              </p>
            ) : r.format === 'JUNIT' ? (
              <>
                <span>
                  JUnit · 通过 {r.passed} · 失败 {r.failed} · 跳过 {r.skipped} · 累计{' '}
                  {(r.durationMs / 1000).toFixed(3)} 秒
                </span>
                {!!r.failedCases?.length && (
                  <span>
                    失败用例在 XML 中的序号 · {r.failedCases.join('、')}
                    {r.failedCases.length < r.failed ? '（前 20 项）' : ''}
                  </span>
                )}
              </>
            ) : (
              <p>
                行覆盖率 {pct.toFixed(2)}%（{r.covered}/{r.lines}）
                {delta != null &&
                  ' · 较上次可见成功运行 ' +
                    (delta > 0 ? '+' : '') +
                    delta.toFixed(2) +
                    ' 个百分点'}
              </p>
            )}
          </div>
        );
      })}
      <small>仅统计各节点最后一次执行的报告。测试计数不能替代命令退出状态。</small>
    </section>
  );
}
