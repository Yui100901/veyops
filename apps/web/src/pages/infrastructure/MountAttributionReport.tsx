import { formatTime } from '../../api';
import type { AttributionReport } from './mount-capacity-data';
import { bytes } from './monitoring-data';

const kindNames = {
  WORKSPACE: '执行工作区',
  ARTIFACT: '登记产物',
  IMAGE: '镜像',
  SHARED_IMAGE_LAYER: '共享镜像层',
};

function amount(value: number | null) {
  return value === null ? '无法估算' : bytes(value);
}

export function MountAttributionReport({ report }: { report: AttributionReport }) {
  return (
    <div className="form-body mount-report">
      <p className="field-note">
        {report.status === 'PARTIAL' ? '部分归因' : '归因完成'} · 检查时间{' '}
        {formatTime(report.observedAt)}
        {' · '}容量采样 {formatTime(report.sampledAt)}
      </p>
      <dl className="monitor-stats">
        {(
          [
            ['挂载点已用', report.usedBytes],
            ['已归因', report.usedBytes === null ? null : report.attributedBytes],
            ['未归因', report.unattributedBytes],
            ['已核实可回收', report.verifiedReclaimableBytes],
          ] as const
        ).map(([label, value]) => (
          <div key={label}>
            <dt>{label}</dt>
            <dd>{amount(value)}</dd>
          </div>
        ))}
      </dl>
      {report.notes.length > 0 && (
        <ul className="mount-report-notes">
          {report.notes.map((note) => (
            <li key={note}>{note}</li>
          ))}
        </ul>
      )}
      {report.items.length ? (
        <div className="table-scroll">
          <table aria-label="已登记对象的磁盘占用">
            <thead>
              <tr>
                <th>登记对象</th>
                <th>占用</th>
                <th>可回收</th>
                <th>相关资源</th>
              </tr>
            </thead>
            <tbody>
              {report.items.map((item, index) => (
                <tr key={index}>
                  <td>
                    <strong>{item.label}</strong>
                    <small className="mount-cell-detail">{kindNames[item.kind]}</small>
                    {item.path && <code className="mount-path">{item.path}</code>}
                  </td>
                  <td>{amount(item.bytes)}</td>
                  <td>{amount(item.reclaimableBytes)}</td>
                  <td>
                    <div className="row-actions">
                      {item.links.map((link) => (
                        <a className="text-link" key={link.href} href={link.href}>
                          {link.label}
                        </a>
                      ))}
                    </div>
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      ) : (
        <p className="mini-empty">
          {report.usedBytes === null
            ? '本次未取得对象占用数据。'
            : '没有定位到此挂载点上的已登记对象。'}
        </p>
      )}
      {report.docker.images.length > 0 && (
        <details>
          <summary>Docker 镜像明细（{report.docker.images.length}）</summary>
          <p className="field-note">
            共享层占用 {amount(report.docker.sharedBytes)}。各镜像逻辑大小含共享层，不能直接相加。
          </p>
          <ul className="mount-report-notes">
            {report.docker.images.map((image) => (
              <li key={image.imageId}>
                <a className="text-link" href={image.href}>
                  {image.tags.join('、') || image.imageId}
                </a>
                {' · '}
                {amount(image.logicalBytes)}
              </li>
            ))}
          </ul>
        </details>
      )}
    </div>
  );
}
